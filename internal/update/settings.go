package update

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// The config.json keys this package owns.
const (
	keyMode    = "update_mode"
	keyChannel = "update_channel"
	keyToken   = "update_token"
)

// Settings are the update keys of config.json, with defaults filled in.
type Settings struct {
	Mode    string // auto, ask, off
	Channel string // stable, beta
	Token   string // update_token; empty when not set
}

// LoadSettings reads the update keys of $home/config.json.
func LoadSettings(home string) (Settings, error) {
	raw, err := configfile.Read(home)
	if err != nil {
		return Settings{Mode: model.UpdateModeAsk, Channel: model.UpdateChannelStable}, err
	}
	var s Settings
	for key, dst := range map[string]*string{keyMode: &s.Mode, keyChannel: &s.Channel, keyToken: &s.Token} {
		if b, ok := raw[key]; ok {
			if err := json.Unmarshal(b, dst); err != nil {
				return s, fmt.Errorf("config key %q: %w", key, err)
			}
		}
	}
	if !ValidMode(s.Mode) {
		s.Mode = model.UpdateModeAsk
	}
	if !ValidChannel(s.Channel) {
		s.Channel = model.UpdateChannelStable
	}
	return s, nil
}

// ValidMode reports whether m is auto, ask or off.
func ValidMode(m string) bool {
	return m == model.UpdateModeAuto || m == model.UpdateModeAsk || m == model.UpdateModeOff
}

// ValidChannel reports whether c is stable or beta.
func ValidChannel(c string) bool {
	return c == model.UpdateChannelStable || c == model.UpdateChannelBeta
}

// SaveSettings changes the update keys of config.json. Empty mode and
// channel keep the value; a nil token keeps it and "" removes it.
func SaveSettings(home, mode, channel string, token *string) error {
	if mode != "" && !ValidMode(mode) {
		return fmt.Errorf("update mode must be auto, ask or off, got %q", mode)
	}
	if channel != "" && !ValidChannel(channel) {
		return fmt.Errorf("update channel must be stable or beta, got %q", channel)
	}
	if mode == "" && channel == "" && token == nil {
		return nil
	}
	return configfile.Update(home, func(raw map[string]json.RawMessage) error {
		set := func(key, v string) {
			b, _ := json.Marshal(v)
			raw[key] = b
		}
		if mode != "" {
			set(keyMode, mode)
		}
		if channel != "" {
			set(keyChannel, channel)
		}
		if token != nil {
			if *token == "" {
				delete(raw, keyToken)
			} else {
				set(keyToken, *token)
			}
		}
		return nil
	})
}

// NewSource is the release source for s: the mirror in KNOLL_UPDATE_BASE,
// else GitHub; the token of the settings, else KNOLL_RELEASE_TOKEN.
func NewSource(s Settings) *Source {
	token := s.Token
	if token == "" {
		token = os.Getenv(TokenEnv)
	}
	return &Source{API: GitHubAPI, Mirror: os.Getenv(BaseEnv), Token: token, Keys: TrustedKeys()}
}
