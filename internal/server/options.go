package server

import (
	"cmp"
	"reflect"
)

// setChanged sets dst to is when the option changed.
func setChanged(dst *string, was, is string) {
	if is != was {
		*dst = is
	}
}

// saveOption sets dst to is when the option changed, or when a request gives the value (given) and the running value was
// the one of config.json or the default (plain), not the one of a flag or a variable.
func saveOption[T comparable](dst *T, given bool, was, is, plain T) {
	if is != was || given && was == plain {
		*dst = is
	}
}

// WithOptions is fc with the options of cfg: config.json then gives what cfg got from flags and the environment.
// OptionDiff finds the options that have no key.
func (fc FileConfig) WithOptions(cfg Config) FileConfig {
	was := Defaults(cfg.Home)
	fc.applyTo(&was)
	setChanged(&fc.Listen, was.Listen, cfg.Listen)
	setChanged(&fc.NodeName, was.NodeName, cfg.NodeName)
	setChanged(&fc.RelayListen, was.RelayListen, cfg.RelayListen)
	setChanged(&fc.Runtime, was.Runtime, cfg.Runtime)
	setChanged(&fc.BuiltinEngine, was.BuiltinEngine, cfg.BuiltinEngine)
	setChanged(&fc.Metrics, was.Metrics, cfg.Metrics)
	fc.RelayHost, fc.InsecureRelay, fc.NoRunner = cfg.RelayHost, cfg.InsecureRelay, cfg.NoRunner
	if cfg.MetricsHistoryDays != was.MetricsHistoryDays {
		fc.MetricsHistoryDays = cfg.MetricsHistoryDays
	}
	r, old := cfg.Relay, was.Relay
	setChanged(&fc.PublicURL, old.PublicURL, r.PublicURL)
	setChanged(&fc.RoutesURL, old.RoutesURL, r.RoutesURL)
	setChanged(&fc.RelayPorts, old.RelayPorts, r.RelayPorts)
	setChanged(&fc.TrustedProxy, old.TrustedProxy, r.TrustedProxy)
	setChanged(&fc.Signup, old.Signup, r.Signup)
	setChanged(&fc.OwnerEmail, old.OwnerEmail, r.OwnerEmail)
	setChanged(&fc.SecretsStore, old.SecretsStore, r.SecretsStore)
	setChanged(&fc.SecretsPassphraseFile, old.SecretsPassphraseFile, r.SecretsPassphraseFile)
	if r.Plans != old.Plans {
		fc.Plans = OnOff(r.Plans)
	}
	if r.SecretVersions != old.SecretVersions {
		fc.SecretVersions = r.SecretVersions
	}
	return fc
}

// optionNames are the flags of the fields of Config and RelayConfig, or the variable of a field without a flag.
var optionNames = map[string]string{
	"Home": "--home", "Listen": "--listen", "RelayHost": "--relay-host", "RelayListen": "--relay-listen",
	"InsecureRelay": "--insecure-relay", "NoRunner": "--no-runner", "BuiltinEngine": "--builtin-engine", "Runtime": "--runtime",
	"NodeName": "--node-name", "Metrics": "--metrics", "MetricsHistoryDays": "--metrics-history-days", "PortIdleTimeout": "--port-idle-timeout",
	"PublicURL": "--public-url", "TrustedProxy": "--trusted-proxy", "RoutesURL": "--routes-url", "RelayPorts": "--relay-ports",
	"Signup": "--signup", "OwnerEmail": "--owner-email", "Plans": "--plans",
	"FreeMembers": "--free-members", "FreeNodes": "--free-nodes", "FreeDens": "--free-dens", "FreeSeats": "--free-seats",
	"SeatMembers": "--seat-members", "SeatNodes": "--seat-nodes", "SeatDens": "--seat-dens", "SeatPriceUSD": "--seat-price-usd",
	"FreeTeamsPerUser": "--free-teams-per-user", "StripeSecretKey": "KNOLL_STRIPE_SECRET_KEY",
	"StripeWebhookSecret": "KNOLL_STRIPE_WEBHOOK_SECRET", "StripePriceID": "KNOLL_STRIPE_PRICE_ID",
	"SMTPURL": "--smtp-url", "SMTPFrom": "--smtp-from", "EmailVerification": "--require-email-verification",
	"SecretsStore": "--secrets-store", "SecretsPassphraseFile": "--secrets-passphrase-file", "SecretVersions": "--secrets-versions",
}

// OptionDiff names the options that differ between a and b, without their values: a value can be a password.
func OptionDiff(a, b Config) []string {
	return append(fieldDiff(reflect.ValueOf(a), reflect.ValueOf(b)), fieldDiff(reflect.ValueOf(a.Relay), reflect.ValueOf(b.Relay))...)
}

func fieldDiff(a, b reflect.Value) []string {
	var names []string
	for i := range a.NumField() {
		f := a.Type().Field(i)
		if f.Type == reflect.TypeFor[RelayConfig]() || !f.Type.Comparable() || a.Field(i).Equal(b.Field(i)) {
			continue
		}
		names = append(names, cmp.Or(optionNames[f.Name], f.Name))
	}
	return names
}
