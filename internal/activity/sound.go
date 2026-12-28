package activity

import (
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// OpenMicrophone logs microphone.open. end logs microphone.close with the bytes that the user sent.
func (l *Log) OpenMicrophone(id string, c Caller, codec string) (end func(bytes int64)) {
	return l.openSound(id, c, codec, "microphone", "bytes_in", "Turned on the microphone", "Turned off the microphone after ")
}

// OpenSpeaker logs speaker.open. end logs speaker.close with the bytes that the listener got.
func (l *Log) OpenSpeaker(id string, c Caller, codec string) (end func(bytes int64)) {
	return l.openSound(id, c, codec, "speaker", "bytes_out", "Started to listen to the sound", "Stopped listening to the sound after ")
}

func (l *Log) openSound(id string, c Caller, codec, action, count, open, closed string) (end func(bytes int64)) {
	start := l.now()
	e := c.Event(id, model.ActivityGroupDisplay, action+".open")
	e.Text, e.Details = open, map[string]any{"codec": codec}
	l.Add(e)
	return func(bytes int64) {
		dur := l.now().Sub(start)
		e := c.Event(id, model.ActivityGroupDisplay, action+".close")
		e.Text = closed + shortDuration(dur)
		e.Details = map[string]any{"duration_ms": dur.Round(time.Millisecond).Milliseconds(), count: bytes}
		l.Add(e)
	}
}
