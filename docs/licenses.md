# Licenses

This page tells you the license of Knoll, and how Knoll follows the licenses of the software of other projects that it ships. It is not legal advice. If your use depends on these terms, ask a lawyer.

## The license of Knoll

Knoll uses the [Apache License 2.0](../LICENSE). In plain words:

- **You may use Knoll for any purpose, also commercially.** You may copy it, change it, and give or sell copies of it or of a work based on it. You pay nothing, and you do not have to publish your changes.
- **Keep the attribution.** When you redistribute Knoll or a work based on it, in source or binary form, give the recipients a copy of [`LICENSE`](../LICENSE) and keep the [`NOTICE`](../NOTICE) file (section 4 of the license). Changed files must say that you changed them. The license gives no right to use the name "Knoll" for your product, other than to tell where it comes from (section 6).
- **No warranty, no liability.** Knoll is provided "AS IS", without warranties or conditions of any kind, express or implied: no guarantee that it works, is fit for a purpose, is secure, or does not infringe rights. No contributor is liable for any damages from its use, also when they knew about the risk (sections 7 and 8). You use Knoll at your own risk.
- **Contributions** come in under the same license, with no other terms (section 5, see [CONTRIBUTING.md](../CONTRIBUTING.md)). The license also gives a patent license from each contributor, which ends for anyone who sues over patents in Knoll.

`LICENSE` is the unchanged text of the Apache License 2.0. `NOTICE` names Knoll and its copyright holder, and holds the NOTICE files of the third-party components that have one.

## Where to find the license files

| Where | What |
|---|---|
| The repository | `LICENSE`, `NOTICE`, `THIRD_PARTY_LICENSES` |
| Each `knoll` and `knoll-desktop` program | `knoll licenses` prints the summary and `NOTICE`. `knoll licenses license`, `notice` and `third-party` print the full files. The programs contain the files, so a copy of the program alone still has them. |
| The app and the web UI | **Settings**, **About**: the license summary, the no-warranty statement, and links to the three files (served by the local server at `/licenses/LICENSE`, `/licenses/NOTICE` and `/licenses/THIRD_PARTY_LICENSES`) |
| CLI archives (`.tar.gz`, `.zip`), Windows install folder, macOS app (`Knoll.app/Contents/Resources/`) | `LICENSE`, `NOTICE`, `THIRD_PARTY_LICENSES` |
| `.deb` package, AppImage | `/usr/share/doc/knoll/` (AppImage: `usr/share/doc/knoll/` inside it) |
| Server images `ghcr.io/mburakdonmez/knoll` and `knoll-dind` | `/usr/share/doc/knoll/` (only in `knoll`), `/usr/share/doc/knoll-sources.txt`, and in `knoll-dind` also `/usr/share/doc/gvisor/` and `/usr/share/doc/docker/` |
| Den images `knoll/shell` and `knoll/desktop` | `/usr/share/doc/<package>/copyright` for each package, `/usr/share/doc/knoll-sources.txt` |
| Homebrew tap | `LICENSE` |

## Third-party software

Each artifact of Knoll contains software of other projects. Knoll does not change it. This table lists what each artifact contains, the license, what the license asks of Knoll, and how Knoll does it.

| Artifact | Third-party software | Licenses | What the license asks | How Knoll does it |
|---|---|---|---|---|
| `knoll`, `knoll-desktop` (all packages) | 54 Go modules and the Go standard library | Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, MIT, MPL-2.0 (`github.com/hashicorp/yamux`) | The license text and copyright notices with each binary copy. Apache-2.0: also the NOTICE files. MPL-2.0: tell where the source code of the MPL files is. | `THIRD_PARTY_LICENSES` has each license text. `NOTICE` has the NOTICE file of `go.yaml.in/yaml/v3`. `THIRD_PARTY_LICENSES` gives the source address of yamux. Each package and each program contains the files. |
| The web UI in the programs | 12 npm packages: React, React DOM, scheduler, wouter, regexparam, use-sync-external-store, xterm.js and its fit add-on, jsQR, noVNC, and the runtime helpers of Vite and Rolldown | MIT, Apache-2.0 (jsQR), MPL-2.0 (noVNC), Unlicense (wouter) | As above | As above. `THIRD_PARTY_LICENSES` gives the source address of noVNC. |
| Windows setup | NSIS installer code, the Microsoft Edge WebView2 Evergreen bootstrapper | zlib/libpng (NSIS), Microsoft software license terms (bootstrapper) | NSIS: nothing in a binary. Microsoft lets apps redistribute the bootstrapper. | Named in `THIRD_PARTY_LICENSES` |
| AppImage | The AppImage runtime, and the GTK, WebKitGTK and other libraries of Ubuntu 22.04 that linuxdeploy copies in | MIT (runtime), mostly LGPL-2.1 and LGPL-2.0 (libraries), and others | LGPL: the license, and the source code or a written offer for it. The user must be able to replace the libraries. | `usr/share/doc/<package>/copyright` and `usr/share/doc/knoll-sources.txt` with the written offer. The libraries stay separate shared files in the AppImage, so a user can replace them (extract with `--appimage-extract`). |
| Den images | Ubuntu 24.04 packages (XFCE, TigerVNC, tini, Python, Git and others), Firefox ESR from Mozilla | GPL-2.0, GPL-3.0, LGPL, MPL-2.0 (Firefox ESR), MIT, BSD and others | GPL and LGPL: the license, and the source code or a written offer for it. MPL-2.0: where the source code is. | `/usr/share/doc/<package>/copyright`, `/usr/share/common-licenses/`, and `/usr/share/doc/knoll-sources.txt` with the source package, version and source address of each package, and the written offer. See [Sources and licenses of the den images](runtimes.md#sources-and-licenses-of-the-den-images). |
| Server image `knoll` | Alpine Linux packages (musl, BusyBox, ca-certificates, tzdata and others) | MIT, GPL-2.0 (BusyBox), MPL-2.0 (ca-certificates) and others | As above | `/usr/share/doc/knoll-sources.txt`: package, version, license, and the aports commit of each source package, and the written offer |
| Server image `knoll-dind` | Alpine Linux packages, Docker Engine, CLI, containerd, runc, Buildx and Compose of the `docker:dind` base image, tini (`docker-init`), gVisor | As above, Apache-2.0 (Docker parts, gVisor), MIT (tini) | Apache-2.0: the license and the NOTICE files. | `/usr/share/doc/docker/` (LICENSE, NOTICE with the NOTICE files of Docker, containerd, runc and Compose and the license of tini, README with the versions and source addresses), `/usr/share/doc/gvisor/`, and `/usr/share/doc/knoll-sources.txt` |

The built-in runtime downloads Docker Engine, gVisor, Lima, a Debian VM image and Alpine Linux on your machine, from their projects, when you turn it on. Knoll does not ship these files. The tools of the release build (Lima and QEMU in build VMs, Go, Bun, Vite, nfpm, linuxdeploy, NSIS) are not in the artifacts, except the parts that the table names.

The icons, images and screenshots in the repository are part of Knoll.

## Source code of the GPL and LGPL software

The den images, the server images and the AppImage contain GPL and LGPL software. Knoll follows the usual practice of Linux distributions:

1. **An exact list.** Each image and the AppImage have `/usr/share/doc/knoll-sources.txt`. It names each source package, its exact version, the binary packages built from it, and the address of its source code: the Launchpad page of the Ubuntu source package version (it keeps every published version), the source of the Firefox ESR version at Mozilla, or the commit of the Alpine aports tree. The image build makes the file again after the last package install, so the list always fits the image.
2. **A written offer.** The same file has a written offer: for at least three years after Knoll last distributes the image or package, the maintainer of Knoll gives any third party who asks a complete copy of the corresponding source code of the GPL and LGPL software in it, for no more than the cost of the copy. Ask in a [GitHub issue](https://github.com/mburakdonmez/knoll/issues) or by email to <donmezmehmetburak@gmail.com>.

To read the file of an image:

```sh
docker run --rm --entrypoint cat knoll/desktop:<imgver> /usr/share/doc/knoll-sources.txt
docker run --rm --entrypoint cat ghcr.io/mburakdonmez/knoll:latest /usr/share/doc/knoll-sources.txt
```

After you install more packages in a den, run `sudo knoll-sources` to write the list again.

## Make the files again

`THIRD_PARTY_LICENSES` and the third-party part of `NOTICE` come from `scripts/third-party-licenses.sh`. Run it after each change of `go.mod` or `ui/bun.lock`:

```sh
(cd ui && bun install --frozen-lockfile)
scripts/third-party-licenses.sh           # write THIRD_PARTY_LICENSES and NOTICE
scripts/third-party-licenses.sh --check   # change nothing, fail when a file is out of date
```

The checks:

- The workflow `ci` runs `scripts/third-party-licenses.sh --check`.
- The workflow `dependabot-licenses` makes the two files again for a Dependabot pull request and pushes them to its branch. See [Dependabot pull requests](releasing.md#dependabot-pull-requests).
- `go test ./scripts/` fails when a Go module of the release builds or an npm package of the UI bundle is not in `THIRD_PARTY_LICENSES` with its version, when the file lists a component that the programs no longer use, when `NOTICE` does not have the NOTICE file of a component, and when a component has a license that is not allowed.
- The allowed licenses are in `allowedLicenses` in `scripts/licenses_test.go`: Apache-2.0, MIT, BSD-2-Clause, BSD-3-Clause, ISC, MPL-2.0, Unlicense, 0BSD, Zlib, CC0-1.0 and BlueOak-1.0.0. A dependency with another license (for example GPL, AGPL, SSPL or a license that the script does not know) needs a decision before it can go into the programs.

`scripts/package-linux.sh` writes the source list and the license files of the AppImage libraries at each build. The Dockerfiles of the images run `knoll-sources` at each build. The four copies of the script (`images/shell/`, `images/desktop/`, `deploy/docker/`, `deploy/dind/`) must stay the same, and `go test ./scripts/` checks it.
