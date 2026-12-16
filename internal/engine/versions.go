package engine

import "fmt"

// Pinned versions. Bump a version together with its checksums.
const (
	dockerVersion = "29.9.2"
	gvisorRelease = "20261130.0"
	limaVersion   = "2.2.1"
	debianBuild   = "20261001-2618"
	alpineVersion = "3.24.3"
)

// dockerArtifact is the static Docker Engine. Docker publishes no checksums
// for these tarballs, so the SHA-256 values were measured and pinned here.
func dockerArtifact(arch string) (artifact, error) {
	sums := map[string]string{
		"x86_64":  "9ac225999fd5e863f7694c728ef23d480616b1e5639328fa309befd4243d69eb",
		"aarch64": "873b3e0207857c3b2f28392fb922f3ea6efe37620c16d4d4aaf2fef409c90b73",
	}
	sizes := map[string]int64{"x86_64": 86374273, "aarch64": 77953959}
	if sums[arch] == "" {
		return artifact{}, fmt.Errorf("no Docker Engine build for %s", arch)
	}
	return artifact{
		Name:   fmt.Sprintf("docker-%s-%s.tgz", dockerVersion, arch),
		URL:    fmt.Sprintf("https://download.docker.com/linux/static/stable/%s/docker-%s.tgz", arch, dockerVersion),
		SHA256: sums[arch],
		Size:   sizes[arch],
	}, nil
}

// gvisorArtifact is the gVisor release tarball (runsc). SHA-512 from the
// release's gvisor.tar.bz2.sha512.
func gvisorArtifact(arch string) (artifact, error) {
	sums := map[string]string{
		"x86_64":  "8f8f9763dc3dc7df0962ad1cd694d06542154f9b56bfc5d385d94efb698a55e5bef9835841840f173725c3a8f029c33d786f6902225dbd05edeb5984fa2c2a55",
		"aarch64": "a4b84d18a5908a9aecf9fc4267d0832d8232a7cb199bd0b29a71c7f08aace9935a2fc98f543b29ac1479524a59a2837ba5e1716d2cf81cf1d0714cb83d07c617",
	}
	sizes := map[string]int64{"x86_64": 85102136, "aarch64": 77992706}
	if sums[arch] == "" {
		return artifact{}, fmt.Errorf("no gVisor build for %s", arch)
	}
	return artifact{
		Name:   fmt.Sprintf("gvisor-%s-%s.tar.bz2", gvisorRelease, arch),
		URL:    fmt.Sprintf("https://storage.googleapis.com/gvisor/releases/release/%s/%s/gvisor.tar.bz2", gvisorRelease, arch),
		SHA512: sums[arch],
		Size:   sizes[arch],
	}, nil
}

// limaArtifact is limactl for macOS. SHA-256 from the release's SHA256SUMS.
func limaArtifact(arch string) (artifact, error) {
	sums := map[string]string{
		"arm64":  "9e9eacce88f37e185c346bad73aa6136f738d8cdf8c3bb23cd42b071824bc66e",
		"x86_64": "6b776e4bc41f358e6ee01fefcc78e2eb26f11635a0fcff632234af77a566c6c4",
	}
	sizes := map[string]int64{"arm64": 38328082, "x86_64": 24958659}
	if sums[arch] == "" {
		return artifact{}, fmt.Errorf("no Lima build for %s", arch)
	}
	name := fmt.Sprintf("lima-%s-Darwin-%s.tar.gz", limaVersion, arch)
	return artifact{
		Name:   name,
		URL:    fmt.Sprintf("https://github.com/lima-vm/lima/releases/download/v%s/%s", limaVersion, name),
		SHA256: sums[arch],
		Size:   sizes[arch],
	}, nil
}

// debianArtifact is the Debian 13 genericcloud VM image. SHA-512 from the
// build's SHA512SUMS.
func debianArtifact(arch string) (artifact, error) {
	debArch := map[string]string{"aarch64": "arm64", "x86_64": "amd64"}[arch]
	sums := map[string]string{
		"aarch64": "d8470b8c6c38fead046c794b5800a5a7b96672d5bcf543cc230ceb0c4b8ace05ed341a0c8928045422243fde26b2f1f2f58e99244c65709ffda2e3d4b674dd5a",
		"x86_64":  "f46f0671a6e5bdec5291ab8972bae2f10e5408c2f64a74078f11efc2f06a436a9d0313ed50e0472542eeabf780e9f7c792ac0a314c6c20507fcd9fd81b468c3d",
	}
	sizes := map[string]int64{"aarch64": 337510400, "x86_64": 341508096}
	if sums[arch] == "" {
		return artifact{}, fmt.Errorf("no Debian image for %s", arch)
	}
	name := fmt.Sprintf("debian-13-genericcloud-%s-%s.qcow2", debArch, debianBuild)
	return artifact{
		Name:   name,
		URL:    fmt.Sprintf("https://cloud.debian.org/images/cloud/trixie/%s/%s", debianBuild, name),
		SHA512: sums[arch],
		Size:   sizes[arch],
	}, nil
}

// alpineArtifact is the Alpine minirootfs, the base of the WSL distribution.
// SHA-256 from the release's .sha256 file.
func alpineArtifact() artifact {
	name := fmt.Sprintf("alpine-minirootfs-%s-x86_64.tar.gz", alpineVersion)
	return artifact{
		Name:   name,
		URL:    "https://dl-cdn.alpinelinux.org/alpine/v3.24/releases/x86_64/" + name,
		SHA256: "f8e1cafba9b1b283b5d30d06f9885c8d2bc161ffe9083ade8e2e157813a53407",
		Size:   3704080,
	}
}
