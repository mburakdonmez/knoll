package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

// settingKeys are the keys `knoll settings set` changes.
var settingKeys = []string{"node_name", "image_source", "image_update_mode", "update_mode", "update_channel", "agents_auto_update", "engine_auto_update", "start_at_login"}

func init() {
	rootCmd.AddCommand(settingsCommand())
}

func settingsCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "settings",
		Short: "Show the settings of this machine",
		Long: "Show the settings of this machine. When `knoll serve` runs, the values come from it; " +
			"else from $KNOLL_HOME/config.json.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, from, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), s)
			}
			if from != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "No knoll serve runs: these are the values in %s.\n", from)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			for _, k := range settingKeys {
				fmt.Fprintf(tw, "%s\t%s\n", k, dash(settingValue(s, k)))
			}
			return tw.Flush()
		},
	}
	pf := cmd.PersistentFlags()
	pf.String("home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.AddCommand(settingsSetCmd())
	return cmd
}

func settingsSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Change a setting: " + strings.Join(settingKeys, ", "),
		Long: "Change a setting. When `knoll serve` runs, it applies the value at once; else the value goes to " +
			"$KNOLL_HOME/config.json.\n\n" +
			"  node_name          the name of this node\n" +
			"  image_source       release (download the signed images) or build (build them on the node)\n" +
			"  image_update_mode  auto, ask or off: what happens to outdated den images after an update\n" +
			"  update_mode        auto, ask or off: updates of Knoll\n" +
			"  update_channel     stable or beta\n" +
			"  agents_auto_update on or off: refresh the AI agent skills that Knoll installed after an update\n" +
			"  engine_auto_update on or off: update gVisor of the built-in runtime once after an update\n" +
			"  start_at_login     on or off: the desktop app starts in the background when you log in",
		Example: `  knoll settings set image_update_mode auto
  knoll settings set image_source build
  knoll settings set start_at_login on`,
		Args:      cobra.ExactArgs(2),
		ValidArgs: settingKeys,
		RunE: func(cmd *cobra.Command, args []string) error {
			key, value := args[0], strings.TrimSpace(args[1])
			in, err := settingInput(key, value)
			if err != nil {
				return err
			}
			home, err := homeDir(cmd)
			if err != nil {
				return err
			}
			api, err := runningServer(cmd.Context(), home)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if api != nil {
				var got model.Settings
				if err := api.do(cmd.Context(), http.MethodPut, "/api/v1/settings", in, &got); err != nil {
					return err
				}
				fmt.Fprintf(out, "Set %s to %s.\n", key, dash(settingValue(got, key)))
				return nil
			}
			if err := saveSetting(home, key, value); err != nil {
				return err
			}
			fmt.Fprintf(out, "Set %s to %s in %s. Knoll uses it from the next start.\n", key, value, configfile.Path(home))
			return nil
		},
	}
}

// settingInput validates value and returns the PUT /api/v1/settings body that sets key.
func settingInput(key, value string) (model.Settings, error) {
	var in model.Settings
	if value == "" {
		return in, fmt.Errorf("%s needs a value", key)
	}
	var err error
	switch key {
	case "node_name":
		if len(value) > 100 {
			err = errors.New("node name is too long: at most 100 characters")
		}
		in.NodeName = value
	case "image_source":
		err = server.ValidateImageSettings("", value)
		in.ImageSource = value
	case "image_update_mode":
		err = server.ValidateImageSettings(value, "")
		in.ImageUpdateMode = value
	case "update_mode":
		if !update.ValidMode(value) {
			err = fmt.Errorf("update mode %q must be auto, ask or off", value)
		}
		in.UpdateMode = value
	case "update_channel":
		if !update.ValidChannel(value) {
			err = fmt.Errorf("update channel %q must be stable or beta", value)
		}
		in.UpdateChannel = value
	case "agents_auto_update":
		on, perr := server.ParseBool(value)
		err = perr
		in.AgentsAutoUpdate = &on
	case "engine_auto_update":
		on, perr := server.ParseBool(value)
		err = perr
		in.EngineAutoUpdate = &on
	case "start_at_login":
		on, perr := server.ParseBool(value)
		err = perr
		in.StartAtLogin = &on
	default:
		err = fmt.Errorf("unknown setting %q: use %s", key, strings.Join(settingKeys, ", "))
	}
	return in, err
}

// saveSetting writes a validated setting to config.json.
func saveSetting(home, key, value string) error {
	switch key {
	case "update_mode":
		return update.SaveSettings(home, value, "", nil)
	case "update_channel":
		return update.SaveSettings(home, "", value, nil)
	}
	return server.UpdateFileConfig(home, func(f *server.FileConfig) error {
		switch key {
		case "node_name":
			f.NodeName = value
		case "image_source":
			f.ImageSource = value
		case "image_update_mode":
			f.ImageUpdateMode = value
		case "agents_auto_update":
			on, _ := server.ParseBool(value)
			f.AgentsAutoUpdate = &on
		case "engine_auto_update":
			on, _ := server.ParseBool(value)
			f.EngineAutoUpdate = &on
		case "start_at_login":
			on, _ := server.ParseBool(value)
			f.StartAtLogin = &on
		}
		return nil
	})
}

// loadSettings reads the settings from the running server, else from config.json (from: its path).
func loadSettings(cmd *cobra.Command) (s model.Settings, from string, err error) {
	home, err := homeDir(cmd)
	if err != nil {
		return s, "", err
	}
	api, err := runningServer(cmd.Context(), home)
	if err != nil {
		return s, "", err
	}
	if api != nil {
		err = api.do(cmd.Context(), http.MethodGet, "/api/v1/settings", nil, &s)
		return s, "", err
	}
	fc, err := server.ReadFileConfig(home)
	if err != nil {
		return s, "", err
	}
	us, err := update.LoadSettings(home)
	if err != nil {
		return s, "", err
	}
	s = model.Settings{NodeName: fc.NodeName, UpdateMode: us.Mode, UpdateChannel: us.Channel, Links: []model.NodeLink{},
		ImageUpdateMode: model.UpdateModeAsk, ImageSource: model.ImageSourceRelease}
	if slices.Contains([]string{model.UpdateModeAuto, model.UpdateModeOff}, fc.ImageUpdateMode) {
		s.ImageUpdateMode = fc.ImageUpdateMode
	}
	if fc.ImageSource == model.ImageSourceBuild {
		s.ImageSource = model.ImageSourceBuild
	}
	auto, engineAuto, login := fc.AgentsAutoUpdateOn(), fc.EngineAutoUpdateOn(), fc.StartAtLoginOn()
	s.AgentsAutoUpdate, s.EngineAutoUpdate, s.StartAtLogin = &auto, &engineAuto, &login
	return s, configfile.Path(home), nil
}

func settingValue(s model.Settings, key string) string {
	switch key {
	case "node_name":
		return s.NodeName
	case "image_source":
		return s.ImageSource
	case "image_update_mode":
		return s.ImageUpdateMode
	case "update_mode":
		return s.UpdateMode
	case "update_channel":
		return s.UpdateChannel
	case "agents_auto_update":
		if s.AgentsAutoUpdate != nil {
			return onOff(*s.AgentsAutoUpdate)
		}
	case "engine_auto_update":
		if s.EngineAutoUpdate != nil {
			return onOff(*s.EngineAutoUpdate)
		}
	case "start_at_login":
		if s.StartAtLogin != nil {
			return onOff(*s.StartAtLogin)
		}
	}
	return ""
}
