package engine

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Published container ports: the guest's ephemeral range, forwarded to the
// same port on the host's 127.0.0.1. Nothing else in the guest reaches the host.
const (
	guestPortLo = 41000
	guestPortHi = 48999
)

func guestPortRange() string { return fmt.Sprintf("%d %d", guestPortLo, guestPortHi) }

// limaConfig is the Lima instance of the macOS engine.
type limaConfig struct {
	Arch      string // guest arch: aarch64 or x86_64
	Image     string // local path of the verified VM image
	Digest    string // algo:hex of the image
	Resources model.EngineResources
	GuestSock string // Docker socket in the guest
	HostSock  string // forwarded socket on the host
	VMType    string // vz
}

// yaml renders lima.yaml. Values are quoted with strconv.Quote, which is
// valid YAML for the plain ASCII paths used here.
func (c limaConfig) yaml() string {
	var b strings.Builder
	fmt.Fprintf(&b, `# Knoll engine VM. Managed by Knoll.
vmType: %s
os: Linux
arch: %s
cpus: %d
memory: %dMiB
disk: %dGiB
images:
- location: %s
  arch: %s
  digest: %s
mounts: []
containerd:
  system: false
  user: false
ssh:
  loadDotSSHPubKeys: false
  forwardAgent: false
  forwardX11: false
video:
  display: none
audio:
  device: none
upgradePackages: false
portForwards:
- guestSocket: %s
  hostSocket: %s
- guestIP: 127.0.0.1
  guestPortRange: [%d, %d]
  proto: tcp
  hostIP: 127.0.0.1
- guestIP: 127.0.0.1
  proto: any
  ignore: true
- guestIP: 0.0.0.0
  guestIPMustBeZero: false
  proto: any
  ignore: true
`, c.VMType, c.Arch, c.Resources.CPUs, c.Resources.MemoryMB, c.Resources.DiskGB,
		strconv.Quote(c.Image), c.Arch, strconv.Quote(c.Digest),
		strconv.Quote(c.GuestSock), strconv.Quote(c.HostSock), guestPortLo, guestPortHi)
	return b.String()
}
