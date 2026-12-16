package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"
)

// linuxConfig describes Docker Engine with runsc on a Linux system: the host
// (Linux), the Lima guest (macOS) or the WSL distribution (Windows).
type linuxConfig struct {
	Name     string // knoll-engine
	Group    string // may use the socket
	Owner    string // user that owns the socket, "" for none
	Bridge   string
	Subnet   string // a /16 for the bridge and the address pools
	Firewall string // "nft": iptables off, own nftables rules; "docker": dockerd manages iptables
	Init     string // "systemd" or "foreground" (WSL without systemd)
	TCP      string // extra TCP listener with mutual TLS, for example 127.0.0.1:23750
	Polkit   bool   // let Owner start and stop the unit without a password
	// PortRange sets the system's ephemeral ports ("41000 48999"), from which
	// Docker picks published host ports (Lima guest only: the VM is ours).
	PortRange string
	// Root moves /opt/<Name> and /etc/<Name> below it (tests and test harnesses); "" for the real system.
	Root string
}

func (c linuxConfig) sysctlPath() string {
	return "/etc/sysctl.d/90-" + c.Name + ".conf"
}

const (
	firewallNft    = "nft"
	firewallDocker = "docker"
	initSystemd    = "systemd"
	initForeground = "foreground"
)

func (c linuxConfig) prefix() string   { return c.Root + "/opt/" + c.Name }
func (c linuxConfig) bin() string      { return c.prefix() + "/bin" }
func (c linuxConfig) etc() string      { return c.Root + "/etc/" + c.Name }
func (c linuxConfig) dataRoot() string { return "/var/lib/" + c.Name }
func (c linuxConfig) execRoot() string { return "/run/" + c.Name }
func (c linuxConfig) socket() string   { return "/run/" + c.Name + ".sock" }
func (c linuxConfig) pidfile() string  { return "/run/" + c.Name + ".pid" }
func (c linuxConfig) unit() string     { return c.Name + ".service" }
func (c linuxConfig) unitPath() string { return "/etc/systemd/system/" + c.unit() }
func (c linuxConfig) tlsDir() string   { return c.etc() + "/tls" }
func (c linuxConfig) nftTable() string { return strings.ReplaceAll(c.Name, "-", "_") }
func (c linuxConfig) polkitPath() string {
	return "/etc/polkit-1/rules.d/50-" + c.Name + ".rules"
}

// gvisorDir keeps one folder per gVisor release after the first gVisor update; bin/runsc then links into it.
func (c linuxConfig) gvisorDir() string { return c.prefix() + "/gvisor" }

// network returns the bridge address (first /24, .1) and the pool for
// user-defined networks (upper half of the /16).
func (c linuxConfig) network() (bridgeCIDR, pool string, err error) {
	p, err := netip.ParsePrefix(c.Subnet)
	if err != nil || !p.Addr().Is4() || p.Bits() != 16 {
		return "", "", fmt.Errorf("subnet %q: want an IPv4 /16", c.Subnet)
	}
	b := p.Masked().Addr().As4()
	return fmt.Sprintf("%d.%d.0.1/24", b[0], b[1]), fmt.Sprintf("%d.%d.128.0/17", b[0], b[1]), nil
}

func (c linuxConfig) daemonJSON() (string, error) {
	bridgeCIDR, pool, err := c.network()
	if err != nil {
		return "", err
	}
	hosts := []string{"unix://" + c.socket()}
	if c.TCP != "" {
		hosts = append(hosts, "tcp://"+c.TCP)
	}
	d := map[string]any{
		"data-root":  c.dataRoot(),
		"exec-root":  c.execRoot(),
		"pidfile":    c.pidfile(),
		"hosts":      hosts,
		"group":      c.Group,
		"log-driver": "json-file",
		"log-opts":   map[string]string{"max-size": "10m", "max-file": "3"},
		"runtimes": map[string]any{
			"runsc": map[string]any{
				"path":        c.bin() + "/runsc",
				"runtimeArgs": runscArgs,
			},
		},
	}
	if c.Firewall == firewallNft {
		// Docker's guidance for a second daemon on one host: no iptables, own bridge.
		// No default-address-pools: with pools, a restarting dockerd deletes the
		// interface "docker0", which belongs to the other daemon (moby configureNetworking).
		d["bridge"] = c.Bridge
		d["iptables"] = false
		d["ip6tables"] = false
	} else {
		d["bip"] = bridgeCIDR
		d["default-address-pools"] = []map[string]any{{"base": pool, "size": 24}}
	}
	if c.TCP != "" {
		d["tlsverify"] = true
		d["tlscacert"] = c.tlsDir() + "/ca.pem"
		d["tlscert"] = c.tlsDir() + "/server-cert.pem"
		d["tlskey"] = c.tlsDir() + "/server-key.pem"
	}
	b, err := json.MarshalIndent(d, "", "  ")
	return string(b) + "\n", err
}

// runscArgs: --overlay2=none keeps root file system changes of a den over a
// stop and a start, --allow-suid lets sudo work in a den (as deploy/dind).
var runscArgs = []string{"--platform=systrap", "--overlay2=none", "--allow-suid"}

// jsonObject cuts the JSON object out of command output that may carry
// other lines (warnings of a remote shell).
func jsonObject(out string) []byte {
	i, j := strings.Index(out, "{"), strings.LastIndex(out, "}")
	if i < 0 || j < i {
		return []byte(out)
	}
	return []byte(out[i : j+1])
}

// fixDaemonJSON sets the runsc runtimeArgs of an existing daemon.json to
// runscArgs and keeps all other settings. changed is false when the file
// already has them.
func fixDaemonJSON(old []byte) (fixed []byte, changed bool, err error) {
	var d map[string]any
	if err := json.Unmarshal(old, &d); err != nil {
		return nil, false, fmt.Errorf("daemon.json: %w", err)
	}
	rts, _ := d["runtimes"].(map[string]any)
	runsc, _ := rts["runsc"].(map[string]any)
	if runsc == nil {
		return nil, false, errors.New("daemon.json has no runsc runtime")
	}
	var have []string
	if args, ok := runsc["runtimeArgs"].([]any); ok {
		for _, a := range args {
			s, _ := a.(string)
			have = append(have, s)
		}
	}
	if slices.Equal(have, runscArgs) {
		return old, false, nil
	}
	runsc["runtimeArgs"] = runscArgs
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, false, err
	}
	return append(b, '\n'), true, nil
}

func (c linuxConfig) nftRules() string {
	s := c.Subnet
	t := c.nftTable()
	return fmt.Sprintf(`table ip %[1]s
delete table ip %[1]s
table ip %[1]s {
	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		ip saddr %[2]s ip daddr != %[2]s masquerade
	}
	chain forward {
		type filter hook forward priority filter; policy accept;
		ip saddr %[2]s ip daddr %[2]s accept
		ip daddr %[2]s ct state established,related accept
		ip daddr %[2]s drop
		ip saddr %[2]s accept
	}
}
`, t, s)
}

// netUp creates the bridge and the NAT and forward rules. Idempotent.
func (c linuxConfig) netUp() (string, error) {
	bridgeCIDR, _, err := c.network()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`#!/bin/sh
# Network of %[1]s: bridge, NAT and forwarding, without iptables chains of other engines.
set -eu
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
mkdir -p %[2]s
ip link show %[3]s >/dev/null 2>&1 || ip link add %[3]s type bridge
ip addr show dev %[3]s | grep -q 'inet %[4]s ' || ip addr add %[4]s dev %[3]s
ip link set %[3]s up
if [ "$(cat /proc/sys/net/ipv4/ip_forward)" != 1 ]; then
	echo 1 > /proc/sys/net/ipv4/ip_forward
	touch %[2]s/ip_forward.set
fi
nft -f %[5]s/nftables.conf
if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
	firewall-cmd --zone=trusted --query-source=%[6]s >/dev/null 2>&1 || firewall-cmd --zone=trusted --add-source=%[6]s >/dev/null
elif nft list chain inet firewalld filter_FORWARD >/dev/null 2>&1; then
	# firewalld of another WSL distribution filters this shared network namespace; no D-Bus reaches it.
	if ! nft list chain inet firewalld filter_FORWARD | grep -q 'comment "%[1]s"'; then
		nft insert rule inet firewalld filter_FORWARD ip daddr %[6]s ct state established,related accept comment '"%[1]s"'
		nft insert rule inet firewalld filter_FORWARD ip saddr %[6]s accept comment '"%[1]s"'
		nft insert rule inet firewalld filter_INPUT ip saddr %[6]s accept comment '"%[1]s"'
	fi
fi
if command -v iptables >/dev/null 2>&1 && iptables -S FORWARD 2>/dev/null | grep -q '^-P FORWARD DROP'; then
	iptables -C FORWARD -s %[6]s -m comment --comment %[1]s -j ACCEPT 2>/dev/null || iptables -I FORWARD -s %[6]s -m comment --comment %[1]s -j ACCEPT
	iptables -C FORWARD -d %[6]s -m conntrack --ctstate RELATED,ESTABLISHED -m comment --comment %[1]s -j ACCEPT 2>/dev/null || iptables -I FORWARD -d %[6]s -m conntrack --ctstate RELATED,ESTABLISHED -m comment --comment %[1]s -j ACCEPT
fi
`, c.Name, c.execRoot(), c.Bridge, bridgeCIDR, c.etc(), c.Subnet), nil
}

// netDown undoes netUp. It never fails.
func (c linuxConfig) netDown() string {
	return fmt.Sprintf(`#!/bin/sh
# Removes the network of %[1]s.
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
nft delete table ip %[4]s 2>/dev/null
if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
	firewall-cmd --zone=trusted --remove-source=%[5]s >/dev/null 2>&1
fi
for chain in filter_FORWARD filter_INPUT; do
	nft -a list chain inet firewalld $chain 2>/dev/null | grep 'comment "%[1]s"' | sed -n 's/.*# handle \([0-9]*\)$/\1/p' |
		while read -r h; do nft delete rule inet firewalld $chain handle "$h"; done
done
if command -v iptables >/dev/null 2>&1; then
	while iptables -D FORWARD -s %[5]s -m comment --comment %[1]s -j ACCEPT 2>/dev/null; do :; done
	while iptables -D FORWARD -d %[5]s -m conntrack --ctstate RELATED,ESTABLISHED -m comment --comment %[1]s -j ACCEPT 2>/dev/null; do :; done
fi
ip link delete %[3]s 2>/dev/null
if [ -e %[2]s/ip_forward.set ]; then
	echo 0 > /proc/sys/net/ipv4/ip_forward
	rm -f %[2]s/ip_forward.set
fi
exit 0
`, c.Name, c.execRoot(), c.Bridge, c.nftTable(), c.Subnet)
}

func (c linuxConfig) systemdUnit() string {
	var b strings.Builder
	fmt.Fprintf(&b, `[Unit]
Description=Knoll engine (Docker Engine with gVisor)
After=network-online.target firewalld.service nftables.service
Wants=network-online.target

[Service]
Type=notify
Environment=PATH=%[1]s:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
`, c.bin())
	if c.Firewall == firewallNft {
		fmt.Fprintf(&b, "ExecStartPre=%s/net-up.sh\n", c.prefix())
	}
	fmt.Fprintf(&b, "ExecStart=%s/dockerd --config-file %s/daemon.json\n", c.bin(), c.etc())
	if c.Owner != "" {
		fmt.Fprintf(&b, "ExecStartPost=/bin/chown %s %s\n", c.Owner, c.socket())
	}
	if c.Firewall == firewallNft {
		fmt.Fprintf(&b, "ExecStopPost=%s/net-down.sh\n", c.prefix())
	}
	b.WriteString(`ExecReload=/bin/kill -s HUP $MAINPID
TimeoutStartSec=120
TimeoutStopSec=60
Restart=on-failure
RestartSec=2
LimitNOFILE=infinity
LimitNPROC=infinity
TasksMax=infinity
Delegate=yes
KillMode=mixed
OOMScoreAdjust=-500

[Install]
WantedBy=multi-user.target
`)
	return b.String()
}

func (c linuxConfig) polkitRule() string {
	return fmt.Sprintf(`// Lets %[1]s start and stop %[2]s without a password.
polkit.addRule(function(action, subject) {
	if (action.id == "org.freedesktop.systemd1.manage-units" &&
	    action.lookup("unit") == "%[2]s" && subject.user == "%[1]s") {
		var verb = action.lookup("verb");
		if (verb == "start" || verb == "stop" || verb == "restart") {
			return polkit.Result.YES;
		}
	}
});
`, c.Owner, c.unit())
}

// runScript runs dockerd in the foreground with the network set up (WSL).
func (c linuxConfig) runScript() string {
	return fmt.Sprintf(`#!/bin/sh
# Runs %[1]s in the foreground. The caller keeps the WSL distribution alive while it runs.
PATH=%[2]s:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export PATH
if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
	mkdir -p /sys/fs/cgroup
	mount -t cgroup2 cgroup2 /sys/fs/cgroup || exit 1
fi
mkdir -p /run /var/log
%[3]s/net-up.sh || exit 1
dockerd --config-file %[4]s/daemon.json >>/var/log/%[1]s.log 2>&1 &
pid=$!
trap 'kill -TERM $pid 2>/dev/null' TERM INT HUP
wait $pid
wait $pid
%[3]s/net-down.sh
`, c.Name, c.bin(), c.prefix(), c.etc())
}

// file is one file the setup writes on the Linux system.
type file struct {
	Path    string
	Mode    int64
	Content string
}

// files lists every configuration file of the engine.
func (c linuxConfig) files() ([]file, error) {
	dj, err := c.daemonJSON()
	if err != nil {
		return nil, err
	}
	fs := []file{{Path: c.etc() + "/daemon.json", Mode: 0o644, Content: dj}}
	if c.Firewall == firewallNft {
		up, err := c.netUp()
		if err != nil {
			return nil, err
		}
		fs = append(fs,
			file{Path: c.etc() + "/nftables.conf", Mode: 0o644, Content: c.nftRules()},
			file{Path: c.prefix() + "/net-up.sh", Mode: 0o755, Content: up},
			file{Path: c.prefix() + "/net-down.sh", Mode: 0o755, Content: c.netDown()},
		)
	}
	if c.PortRange != "" {
		fs = append(fs, file{Path: c.sysctlPath(), Mode: 0o644, Content: "net.ipv4.ip_local_port_range = " + c.PortRange + "\n"})
	}
	switch c.Init {
	case initSystemd:
		fs = append(fs, file{Path: c.unitPath(), Mode: 0o644, Content: c.systemdUnit()})
		if c.Polkit && c.Owner != "" {
			fs = append(fs, file{Path: c.polkitPath(), Mode: 0o644, Content: c.polkitRule()})
		}
	case initForeground:
		fs = append(fs, file{Path: c.prefix() + "/run.sh", Mode: 0o755, Content: c.runScript()})
	}
	return fs, nil
}

const heredocEnd = "KNOLL_ENGINE_EOF"

// setupScript is the root script that installs the engine. binSrc is a
// directory whose content is copied to the bin directory ("" when the
// binaries are already there). It does not start the engine. Idempotent.
func (c linuxConfig) setupScript(binSrc string) (string, error) {
	fs, err := c.files()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, `#!/bin/sh
# Sets up %[1]s (Docker Engine with gVisor) for Knoll. Safe to run again.
set -eu
umask 022
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
mkdir -p %[2]s %[3]s %[4]s
if ! getent group %[5]s >/dev/null 2>&1; then
	if command -v groupadd >/dev/null 2>&1; then groupadd --system %[5]s; else addgroup -S %[5]s; fi
	touch %[4]s/group-created
fi
`, c.Name, c.bin(), c.prefix(), c.etc(), c.Group)
	if c.Owner != "" {
		fmt.Fprintf(&b, `if ! id -nG %[1]s | tr ' ' '\n' | grep -qx %[2]s; then
	if command -v usermod >/dev/null 2>&1; then usermod -aG %[2]s %[1]s; else addgroup %[1]s %[2]s; fi
fi
`, shellQuote(c.Owner), c.Group)
	}
	if binSrc != "" {
		fmt.Fprintf(&b, `rm -rf %[1]s.new
mkdir -p %[1]s.new
cp -R %[2]s/. %[1]s.new/
chown -R root:root %[1]s.new
chmod -R go-w %[1]s.new
rm -rf %[1]s %[3]s
mv %[1]s.new %[1]s
`, c.bin(), shellQuote(binSrc), c.gvisorDir())
	}
	for _, f := range fs {
		if strings.Contains(f.Content, heredocEnd) {
			return "", fmt.Errorf("%s contains the heredoc marker", f.Path)
		}
		write := fmt.Sprintf("mkdir -p %s\ncat > %s <<'%s'\n%s%s\nchmod %o %s\n",
			path.Dir(f.Path), f.Path, heredocEnd, f.Content, heredocEnd, f.Mode, f.Path)
		if f.Path == c.polkitPath() {
			write = "if [ -d /etc/polkit-1 ]; then\n" + write + "fi\n"
		}
		b.WriteString(write)
	}
	if c.PortRange != "" {
		fmt.Fprintf(&b, "sysctl -q -p %s\n", c.sysctlPath())
	}
	if c.Init == initSystemd {
		b.WriteString("systemctl daemon-reload\n")
	}
	fmt.Fprintf(&b, "echo %s set up\n", c.Name)
	return b.String(), nil
}

// removeScript is the root script that deletes everything setupScript and
// the running engine created, including all containers and images.
func (c linuxConfig) removeScript() string {
	var b strings.Builder
	fmt.Fprintf(&b, `#!/bin/sh
# Removes %[1]s and all its data (containers, images, volumes).
set -u
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
`, c.Name)
	if c.Init == initSystemd {
		fmt.Fprintf(&b, `if [ -e %[1]s ]; then
	systemctl stop %[2]s 2>/dev/null
	systemctl disable %[2]s 2>/dev/null
fi
rm -f %[1]s %[3]s
systemctl daemon-reload 2>/dev/null
systemctl reset-failed %[2]s 2>/dev/null
`, c.unitPath(), c.unit(), c.polkitPath())
	}
	if c.Firewall == firewallNft {
		fmt.Fprintf(&b, "[ -x %[1]s/net-down.sh ] && %[1]s/net-down.sh\n", c.prefix())
	}
	fmt.Fprintf(&b, `awk '{print $2}' /proc/mounts | grep -E '^(%[1]s|%[4]s)(/|$)' | sort -r | while read -r m; do umount -l "$m" 2>/dev/null; done
if [ -e %[2]s/group-created ]; then
	if command -v groupdel >/dev/null 2>&1; then groupdel %[3]s; else delgroup %[3]s; fi
fi
rm -rf %[1]s %[4]s %[5]s %[2]s %[6]s %[7]s %[9]s
echo %[8]s removed
`, c.dataRoot(), c.etc(), c.Group, c.execRoot(), c.prefix(), c.socket(), c.pidfile(), c.Name, c.sysctlPath())
	return b.String()
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=@") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
