package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func hostCfg() linuxConfig {
	return linuxConfig{
		Name: "knoll-engine", Group: "knoll", Owner: "me", Bridge: "knoll0", Subnet: "10.213.0.0/16",
		Firewall: firewallNft, Init: initSystemd, Polkit: true,
	}
}

func mustContain(t *testing.T, what, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Errorf("%s lacks %q:\n%s", what, p, s)
		}
	}
}

func TestDaemonJSONNft(t *testing.T) {
	s, err := hostCfg().daemonJSON()
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		t.Fatal(err)
	}
	if d["iptables"] != false || d["ip6tables"] != false || d["bridge"] != "knoll0" {
		t.Fatalf("firewall settings: %v", d)
	}
	if _, ok := d["default-address-pools"]; ok {
		t.Fatal("nft mode must not set default-address-pools (dockerd then deletes docker0 of other daemons)")
	}
	if d["data-root"] != "/var/lib/knoll-engine" || d["exec-root"] != "/run/knoll-engine" || d["pidfile"] != "/run/knoll-engine.pid" {
		t.Fatalf("roots: %v", d)
	}
	hosts := d["hosts"].([]any)
	if len(hosts) != 1 || hosts[0] != "unix:///run/knoll-engine.sock" {
		t.Fatalf("hosts %v", hosts)
	}
	runsc := d["runtimes"].(map[string]any)["runsc"].(map[string]any)
	if runsc["path"] != "/opt/knoll-engine/bin/runsc" {
		t.Fatalf("runsc %v", runsc)
	}
	if _, ok := d["tlsverify"]; ok {
		t.Fatal("no TLS without TCP")
	}
}

func TestDaemonJSONDockerModeTLS(t *testing.T) {
	c := hostCfg()
	c.Firewall, c.TCP = firewallDocker, "127.0.0.1:23750"
	s, err := c.daemonJSON()
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		t.Fatal(err)
	}
	if d["bip"] != "10.213.0.1/24" || d["iptables"] != nil {
		t.Fatalf("docker mode: %v", d)
	}
	pools := d["default-address-pools"].([]any)
	if pools[0].(map[string]any)["base"] != "10.213.128.0/17" {
		t.Fatalf("pools %v", pools)
	}
	if d["tlsverify"] != true || d["tlscacert"] != "/etc/knoll-engine/tls/ca.pem" || d["tlskey"] != "/etc/knoll-engine/tls/server-key.pem" {
		t.Fatalf("tls %v", d)
	}
	if hosts := d["hosts"].([]any); len(hosts) != 2 || hosts[1] != "tcp://127.0.0.1:23750" {
		t.Fatalf("hosts %v", hosts)
	}
}

func TestNetworkValidation(t *testing.T) {
	for _, s := range []string{"10.213.0.0/24", "fd00::/16", "nope"} {
		c := hostCfg()
		c.Subnet = s
		if _, err := c.daemonJSON(); err == nil {
			t.Errorf("subnet %q accepted", s)
		}
	}
}

func TestNetScripts(t *testing.T) {
	c := hostCfg()
	up, err := c.netUp()
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "net-up", up,
		"ip link add knoll0 type bridge", "ip addr add 10.213.0.1/24 dev knoll0",
		"nft -f /etc/knoll-engine/nftables.conf",
		"firewall-cmd --zone=trusted --add-source=10.213.0.0/16",
		"nft insert rule inet firewalld filter_FORWARD ip saddr 10.213.0.0/16 accept comment '\"knoll-engine\"'",
		"iptables -I FORWARD -s 10.213.0.0/16 -m comment --comment knoll-engine -j ACCEPT")
	down := c.netDown()
	mustContain(t, "net-down", down,
		"nft delete table ip knoll_engine", "firewall-cmd --zone=trusted --remove-source=10.213.0.0/16",
		`grep 'comment "knoll-engine"'`, "ip link delete knoll0", "exit 0")
	if strings.Contains(down, "docker0") || strings.Contains(up, "docker0") {
		t.Fatal("scripts must never touch docker0")
	}
	mustContain(t, "nft rules", c.nftRules(),
		"table ip knoll_engine {", "ip saddr 10.213.0.0/16 ip daddr != 10.213.0.0/16 masquerade",
		"ip daddr 10.213.0.0/16 ct state established,related accept", "ip daddr 10.213.0.0/16 drop")
}

func TestSystemdUnitAndPolkit(t *testing.T) {
	c := hostCfg()
	u := c.systemdUnit()
	mustContain(t, "unit", u,
		"Type=notify", "ExecStartPre=/opt/knoll-engine/net-up.sh",
		"ExecStart=/opt/knoll-engine/bin/dockerd --config-file /etc/knoll-engine/daemon.json",
		"ExecStartPost=/bin/chown me /run/knoll-engine.sock", "ExecStopPost=/opt/knoll-engine/net-down.sh",
		"Delegate=yes", "KillMode=mixed", "Environment=PATH=/opt/knoll-engine/bin:")
	mustContain(t, "polkit", c.polkitRule(), `action.lookup("unit") == "knoll-engine.service"`, `subject.user == "me"`)

	c.Firewall, c.Owner = firewallDocker, ""
	u = c.systemdUnit()
	if strings.Contains(u, "net-up") || strings.Contains(u, "chown") {
		t.Fatalf("docker mode unit: %s", u)
	}
}

func TestSetupAndRemoveScripts(t *testing.T) {
	c := hostCfg()
	s, err := c.setupScript("/home/me/.knoll/engine/bin")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "setup", s,
		"set -eu", "groupadd --system knoll", "usermod -aG knoll me",
		"cp -R /home/me/.knoll/engine/bin/. /opt/knoll-engine/bin.new/", "chown -R root:root /opt/knoll-engine/bin.new",
		"cat > /etc/knoll-engine/daemon.json <<'KNOLL_ENGINE_EOF'", "cat > /etc/systemd/system/knoll-engine.service",
		"if [ -d /etc/polkit-1 ]; then", "systemctl daemon-reload")
	if strings.Contains(s, "systemctl start") || strings.Contains(s, "enable") {
		t.Fatal("setup must not start or enable the engine")
	}
	// Every heredoc closes on its own line.
	if n, m := strings.Count(s, "<<'"+heredocEnd+"'"), strings.Count(s, "\n"+heredocEnd+"\n"); n != m || n == 0 {
		t.Fatalf("heredocs %d, closers %d", n, m)
	}
	r := c.removeScript()
	mustContain(t, "remove", r,
		"systemctl stop knoll-engine.service", "rm -f /etc/systemd/system/knoll-engine.service /etc/polkit-1/rules.d/50-knoll-engine.rules",
		"/opt/knoll-engine/net-down.sh", "grep -E '^(/var/lib/knoll-engine|/run/knoll-engine)(/|$)'",
		"groupdel knoll", "rm -rf /var/lib/knoll-engine /run/knoll-engine /opt/knoll-engine /etc/knoll-engine /run/knoll-engine.sock")

	w := c
	w.Init, w.Owner, w.TCP = initForeground, "", "127.0.0.1:23750"
	fs, err := w.files()
	if err != nil {
		t.Fatal(err)
	}
	var run string
	for _, f := range fs {
		if f.Path == "/etc/systemd/system/knoll-engine.service" {
			t.Fatal("foreground mode has no unit")
		}
		if f.Path == "/opt/knoll-engine/run.sh" {
			run = f.Content
		}
	}
	mustContain(t, "run.sh", run, "net-up.sh", "dockerd --config-file /etc/knoll-engine/daemon.json", "net-down.sh", "cgroup2")
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{"me": "me", "a b": "'a b'", "it's": `'it'\''s'`, "": "''"} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLimaYAML(t *testing.T) {
	y := limaConfig{
		Arch: "aarch64", Image: "/Users/x/.knoll/engine/images/debian.qcow2", Digest: "sha512:abc",
		Resources: model.EngineResources{CPUs: 2, MemoryMB: 2048, DiskGB: 20},
		GuestSock: "/run/knoll-engine.sock", HostSock: "/Users/x/.knoll/engine/docker.sock", VMType: "vz",
	}.yaml()
	mustContain(t, "lima.yaml", y,
		"vmType: vz", "arch: aarch64", "cpus: 2", "memory: 2048MiB", "disk: 20GiB",
		`- location: "/Users/x/.knoll/engine/images/debian.qcow2"`, `digest: "sha512:abc"`,
		"mounts: []", "system: false", "loadDotSSHPubKeys: false", "display: none",
		`guestSocket: "/run/knoll-engine.sock"`, `hostSocket: "/Users/x/.knoll/engine/docker.sock"`,
		"guestPortRange: [41000, 48999]\n  proto: tcp\n  hostIP: 127.0.0.1",
		"- guestIP: 127.0.0.1\n  proto: any\n  ignore: true",
		"- guestIP: 0.0.0.0\n  guestIPMustBeZero: false\n  proto: any\n  ignore: true")
	// The ignore rules come after the only forward rule (Lima uses the first match).
	if strings.Index(y, "ignore: true") < strings.Index(y, "guestPortRange: [41000, 48999]") {
		t.Fatal("ignore rules must follow the forward rule")
	}
	if strings.Contains(y, "\t") {
		t.Fatal("YAML must not contain tabs")
	}
}

func TestGuestPortRange(t *testing.T) {
	c := hostCfg()
	c.Firewall, c.PortRange = firewallDocker, guestPortRange()
	s, err := c.setupScript("")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "setup", s, "net.ipv4.ip_local_port_range = 41000 48999", "sysctl -q -p /etc/sysctl.d/90-knoll-engine.conf")
	mustContain(t, "remove", c.removeScript(), "/etc/sysctl.d/90-knoll-engine.conf")
	if s, _ := hostCfg().setupScript(""); strings.Contains(s, "ip_local_port_range") {
		t.Fatal("the host's port range must stay untouched")
	}
}

func TestMergeResources(t *testing.T) {
	got := mergeResources(defaultResources(), &model.EngineResources{CPUs: 2})
	if got != (model.EngineResources{CPUs: 2, MemoryMB: DefaultMemoryMB, DiskGB: DefaultDiskGB}) {
		t.Fatalf("merge %+v", got)
	}
	if mergeResources(defaultResources(), nil) != defaultResources() {
		t.Fatal("nil merge")
	}
}
