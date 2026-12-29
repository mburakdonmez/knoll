package launchd

import (
	"errors"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/server"
)

// Options are what a service gives its server.
type Options struct {
	Config server.Config
	Other  []string // the names of variables that are no option of Knoll, but can change what it does
}

// plainEnv are variables that change nothing in Knoll.
var plainEnv = []string{"KNOLL_HOME", "PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "TMPDIR"}

// Options reads the options of s with the state folder home, as `knoll serve` does.
func (s *Service) Options(home string) (o Options, err error) {
	if len(s.Args) == 0 || s.Args[0] != "serve" {
		return o, errors.New("the service does not start knoll serve")
	}
	file, err := server.ReadFileConfig(home)
	if err != nil {
		return o, err
	}
	known := map[string]bool{}
	for _, k := range plainEnv {
		known[k] = true
	}
	// A flag can repair a wrong variable: ApplyFlags checks the result.
	o.Config, _ = server.ConfigFor(home, file, func(k string) string { known[k] = true; return s.Env[k] })
	f := pflag.NewFlagSet("serve", pflag.ContinueOnError)
	server.AddFlags(f)
	if err = f.Parse(s.Args[1:]); err == nil {
		err = server.ApplyFlags(f, &o.Config)
	}
	if err != nil { // its text can show a value
		return o, errors.New("knoll serve does not accept the options of the service: the log of the service tells why")
	}
	for k := range s.Env {
		if !known[k] && !strings.HasPrefix(k, "LC_") {
			o.Other = append(o.Other, k)
		}
	}
	return o, nil
}

// Diff names the options that a server with the Config app does not have as the service has them. It gives no value.
func (o Options) Diff(app server.Config) []string {
	names := append(server.OptionDiff(o.Config, app), o.Other...)
	slices.Sort(names)
	return names
}

// DiffFile is Diff for a server that gets its options only from the config.json of home, as an app that starts at login.
func (o Options) DiffFile(home string) ([]string, error) {
	file, err := server.ReadFileConfig(home)
	if err != nil {
		return nil, err
	}
	app, err := FileOnly(home, file)
	return o.Diff(app), err
}

// FileOnly is the Config of a server that gets its options only from file.
func FileOnly(home string, file server.FileConfig) (server.Config, error) {
	return server.ConfigFor(home, file, func(string) string { return "" })
}
