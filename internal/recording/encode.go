package recording

import (
	"fmt"
	"strconv"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Normalize fills the defaults of o and checks its ranges.
func Normalize(o model.RecordOptions) (model.RecordOptions, error) {
	switch o.Format {
	case "":
		o.Format = model.RecordFormatMP4
	case model.RecordFormatMP4, model.RecordFormatWebM:
	default:
		return o, fmt.Errorf("format must be %s or %s", model.RecordFormatMP4, model.RecordFormatWebM)
	}
	switch {
	case o.FPS == 0:
		o.FPS = model.RecordFPSDefault
	case o.FPS < 1 || o.FPS > model.RecordFPSMax:
		return o, fmt.Errorf("fps must be between 1 and %d", model.RecordFPSMax)
	}
	switch {
	case o.Scale == 0:
		o.Scale = 1
	case o.Scale < model.RecordScaleMin || o.Scale > 1:
		return o, fmt.Errorf("scale must be between %g and 1", model.RecordScaleMin)
	}
	if o.MaxDurationSec < 0 || o.MaxBytes < 0 {
		return o, fmt.Errorf("max_duration_sec and max_bytes must not be negative")
	}
	return o, nil
}

// Ext is the file extension of a format, without the dot.
func Ext(format string) string {
	if format == model.RecordFormatWebM {
		return "webm"
	}
	return "mp4"
}

// ContentType is the MIME type of a format.
func ContentType(format string) string {
	if format == model.RecordFormatWebM {
		return "video/webm"
	}
	return "video/mp4"
}

// OutputSize is the video size for a screen of w x h at scale: even sides.
func OutputSize(w, h int, scale float64) (int, int) {
	even := func(v float64) int { return max(2, int(v)/2*2) }
	return even(float64(w) * scale), even(float64(h) * scale)
}

// FFmpegArgs are the arguments of the encoder. It reads bgr0 frames of
// w x h from stdin, stamps each with the time it arrives, makes a constant
// frame rate from them and writes the video to stdout.
func FFmpegArgs(o model.RecordOptions, w, h int) []string {
	ow, oh := OutputSize(w, h, o.Scale)
	fps := strconv.Itoa(o.FPS)
	gop := strconv.Itoa(2 * o.FPS)
	args := []string{"ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "error",
		"-f", "rawvideo", "-pix_fmt", "bgr0", "-video_size", fmt.Sprintf("%dx%d", w, h),
		"-use_wallclock_as_timestamps", "1", "-i", "pipe:0",
		"-vf", fmt.Sprintf("fps=%s,scale=%d:%d:flags=bicubic", fps, ow, oh),
	}
	if o.Format == model.RecordFormatWebM {
		return append(args, "-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-row-mt", "1",
			"-b:v", "0", "-crf", "40", "-g", gop, "-pix_fmt", "yuv420p", "-f", "webm", "pipe:1")
	}
	return append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "30", "-g", gop,
		"-pix_fmt", "yuv420p", "-movflags", "+frag_keyframe+empty_moov+default_base_moof", "-frag_duration", "1000000", "-f", "mp4", "pipe:1")
}
