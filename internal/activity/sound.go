package activity

import (
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// OpenSpeaker logs speaker.open. end logs speaker.close with the bytes that the listener got.
func (l *Log) OpenSpeaker(id string, c Caller, codec string) (end func(bytes int64)) {
	start := l.now()
	e := c.Event(id, model.ActivityGroupDisplay, "speaker.open")
	e.Text, e.Details = "Started to listen to the sound", map[string]any{"codec": codec}
	l.Add(e)
	return func(bytes int64) {
		dur := l.now().Sub(start)
		e := c.Event(id, model.ActivityGroupDisplay, "speaker.close")
		e.Text = "Stopped listening to the sound after " + shortDuration(dur)
		e.Details = map[string]any{"duration_ms": dur.Round(time.Millisecond).Milliseconds(), "bytes_out": bytes}
		l.Add(e)
	}
}
