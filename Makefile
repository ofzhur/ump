# UMP — Universal Machine Provisioner
#
#   make              build ./ump for this machine
#   make install      install ump into $(go env GOBIN), else $(go env GOPATH)/bin
#   make check        gofmt, go vet, the tests and the script checks (what CI runs)
#   make dist         cross-compile release binaries into dist/
#   make packages     the deb and rpm packages into dist/pkg/
#   make release      check, dist, packages; publish them and get.sh to the storage, attach the packages to the GitHub release
#   make help         list the targets
#
# VERSION is taken from `git describe` (tags v*) and compiled into the
# binary; override it with `make VERSION=v1.2.3`. Binaries are static
# (CGO off), stripped and built with -trimpath.

MODULE     := github.com/ofzhur/ump
BINARY     := ump
VERSION    ?= $(shell git describe --tags --match 'v*' --dirty 2>/dev/null || echo dev)
BUILDFLAGS ?= -trimpath
LDFLAGS    := -s -w -X $(MODULE)/internal/cli.Version=$(VERSION)
PLATFORMS  ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64
# the packages: their architectures, and nfpm, which builds them (go install into a temporary directory)
PKG_ARCHS    ?= amd64 arm64
NFPM_VERSION ?= v2.48.0

export CGO_ENABLED := 0

# the images are built for both architectures; RESCUE_ARCH=amd64,
# OS_ARCH=arm64 or FREEBSD_ARCH=arm64 limits a target to one, and the
# QEMU test takes one
IMAGE_ARCHS ?= amd64 arm64
RESCUE_ARCH ?= $(IMAGE_ARCHS)
OS_ARCH     ?= $(IMAGE_ARCHS)
FREEBSD_ARCH ?= $(IMAGE_ARCHS)
# the base images to build: OS_LIST="ubuntu-24.04 ubuntu-22.04 debian-13 debian-12" for others
OS_LIST     ?= ubuntu-26.04
# the FreeBSD releases to build and to test: FREEBSD_LIST=15.1 for one
FREEBSD_LIST ?= 15.1 14.5
# the Talos to test
TALOS_OS    ?= talos-1.15
TEST_ARCH   ?= $(shell uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
# the images carry the day they were built as their version
IMAGE_VERSION ?= $(shell date -u +%Y.%m.%d)
CONTAINER  ?= $(shell command -v docker || command -v podman)

.PHONY: all build install test vet fmt fmt-check check scripts-check network-test install-guards-test disks-test keep-plan-test freebsd-plan-test freebsd-render-test talos-plan-test talos-test freebsd-install-test keep-loop-test keep-data-test erase-test erase-loop-test fuzz dist packages package-test notices release release-assets clean help images rescue-image rescue-test pxe-test pxe-install-test os-image freebsd-image freebsd-test freebsd-sources-test upload

all: build

build: ## build ./ump for the current platform
	go build $(BUILDFLAGS) -ldflags '$(LDFLAGS)' -o $(BINARY) ./cmd/ump

install: ## install ump into GOBIN (or GOPATH/bin)
	go install $(BUILDFLAGS) -ldflags '$(LDFLAGS)' ./cmd/ump

test: ## run the tests (those of pkg/install take about 8 minutes, and go test ends at 10 by itself)
	go test -timeout 30m ./...

vet: ## run go vet
	go vet ./...

fmt: ## format the sources with gofmt
	gofmt -w cmd install internal pkg packaging profiles

fmt-check:
	@out="$$(gofmt -l cmd install internal pkg packaging profiles)"; \
	if [ -n "$$out" ]; then echo "files need gofmt:"; echo "$$out"; exit 1; fi

scripts-check: ## syntax-check the shell scripts of the rescue images, the installer and the packages
	@for f in images/*.sh images/rescue/*.sh images/base/*.sh images/freebsd/*.sh images/talos/*.sh install/install.sh packaging/*.sh; do bash -n "$$f" || exit 1; done
	@bash -n images/rescue/overlay/usr/local/sbin/ump-pxe
	@bash -n images/rescue/overlay/usr/local/sbin/ump-install-run
	@for f in images/rescue/finish.sh images/rescue/overlay/usr/local/sbin/ump-rescue-setup images/base/finish.sh images/freebsd/overlay/etc/rc.d/* install/get.sh packaging/scripts/*.sh; do sh -n "$$f" || exit 1; done
	@for f in install/freebsd/install.sh images/test-freebsd-render.sh; do sh -n "$$f" || exit 1; done
	@for f in install/survey.sh install/erase.sh; do sh -n "$$f" || exit 1; done

network-test: ## render the network configuration of install.sh for every case and compare it with images/testdata/network (needs bash 4 or later and jq)
	@images/test-network.sh

install-guards-test: ## what install.sh makes sure of before it writes, for every machine of images/testdata/install-guards: the plan, the refusals, what is released and wiped, how a run ends, which files it asks for, what --checked refuses, the plans of the published layouts (needs bash 4 or later and jq)
	@images/test-install-guards.sh

keep-plan-test: ## make the keep-data plan of install.sh for every machine of images/testdata/keep-data and compare; check its guards (needs bash 4 or later and jq)
	@images/test-keep-plan.sh

freebsd-plan-test: ## plan FreeBSD with install.sh for every machine of images/testdata/freebsd and compare: the plan, the boot config and plan.json for its rescue system, the refusals; check the staging (needs bash 4 or later and jq)
	@images/test-freebsd-plan.sh

freebsd-render-test: ## render what install/freebsd/install.sh plans and writes (the disks of a plan found again, the partitions and the pool, rc.conf for every uplink, pf.conf, loader.conf, the record) and compare it with images/testdata/freebsd-render (needs sh and jq)
	@images/test-freebsd-render.sh

talos-plan-test: ## install Talos with install.sh and stub commands on every machine of images/testdata/talos and compare: the disk, the refusals, the order of the writes, what a failure at each step leaves; no word of the machine configuration may come out (needs bash 4 or later and jq)
	@images/test-talos-plan.sh

check: fmt-check vet test scripts-check network-test install-guards-test keep-plan-test freebsd-plan-test freebsd-render-test talos-plan-test ## gofmt, go vet, the tests, the script syntax checks, the network test, the test of what the installer checks before it writes, the keep-data plan test, the FreeBSD plan test, the render test of the installer for FreeBSD and the Talos plan test

FUZZTIME ?= 10s

fuzz: ## run each fuzz target for FUZZTIME (default 10s): the PXE server's TFTP packets, hellos and reports, Talos machine configurations, and the looks at disks
	go test -run '^$$' -fuzz '^FuzzParse$$' -fuzztime $(FUZZTIME) ./internal/pxe/tftp
	go test -run '^$$' -fuzz '^FuzzParseHello$$' -fuzztime $(FUZZTIME) ./internal/pxe
	go test -run '^$$' -fuzz '^FuzzParseReport$$' -fuzztime $(FUZZTIME) ./internal/pxe
	go test -run '^$$' -fuzz '^FuzzParse$$' -fuzztime $(FUZZTIME) ./internal/talos
	go test -run '^$$' -fuzz '^FuzzEdits$$' -fuzztime $(FUZZTIME) ./internal/talos
	go test -run '^$$' -fuzz '^FuzzParse$$' -fuzztime $(FUZZTIME) -fuzzminimizetime 10x ./pkg/disks

dist: ## cross-compile into dist/ump-<os>-<arch> for $(PLATFORMS), with SHA256SUMS and VERSION
	@rm -rf dist && mkdir -p dist
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; out=dist/$(BINARY)-$$os-$$arch; \
		if [ "$$os" = windows ]; then out=$$out.exe; fi; \
		echo "  $$out"; \
		GOOS=$$os GOARCH=$$arch go build $(BUILDFLAGS) -ldflags '$(LDFLAGS)' -o $$out ./cmd/ump || exit 1; \
	done
	@cd dist && (command -v sha256sum >/dev/null && sha256sum $(BINARY)-* || shasum -a 256 $(BINARY)-*) > SHA256SUMS
	@echo '$(VERSION)' > dist/VERSION
	@images/notices.sh dist/THIRD_PARTY_NOTICES
	@echo "  dist/SHA256SUMS dist/VERSION ($(VERSION)) dist/THIRD_PARTY_NOTICES"

notices: ## rewrite THIRD_PARTY_NOTICES from the Go modules compiled into ump
	images/notices.sh THIRD_PARTY_NOTICES

packages: ## build the deb and rpm packages for PKG_ARCHS into dist/pkg/, with SHA256SUMS and VERSION (refuses a -dirty VERSION unless FORCE=1)
	@VERSION='$(VERSION)' LDFLAGS='$(LDFLAGS)' ARCHS='$(PKG_ARCHS)' NFPM_VERSION='$(NFPM_VERSION)' packaging/build.sh

package-test: ## install, upgrade and remove the packages in Debian, Ubuntu, Fedora and Rocky containers, verify the units, run the check unit under systemd
	packaging/test.sh

release: check dist packages ## check, dist, packages; publish the binaries (bin/), the packages (pkg/) and get.sh to UPLOAD_TARGET (s3://, scp:// or file://), then release-assets
	images/upload.sh scripts bin pkg
	@$(MAKE) --no-print-directory release-assets

release-assets: ## attach dist/pkg/ to the GitHub release of VERSION (gh; DRY_RUN=1 says what it would do)
	@if [ "$(DRY_RUN)" = 1 ]; then echo "would run: gh release upload $(VERSION) $(wildcard dist/pkg/*.deb dist/pkg/*.rpm) dist/pkg/SHA256SUMS --clobber"; \
	elif gh release view '$(VERSION)' >/dev/null 2>&1; then gh release upload '$(VERSION)' dist/pkg/*.deb dist/pkg/*.rpm dist/pkg/SHA256SUMS --clobber; \
	else echo "no GitHub release $(VERSION) yet: gh release create $(VERSION), then make release-assets"; fi

clean: ## remove the binary and dist/
	rm -rf $(BINARY) $(BINARY).exe dist

images: rescue-image os-image freebsd-image ## build every image for every architecture

rescue-image: ## build the rescue image for RESCUE_ARCH (default: amd64 and arm64) in a privileged Debian container
	@for arch in $(RESCUE_ARCH); do \
		$(CONTAINER) run --rm --privileged \
			-v "$(CURDIR)/images/rescue:/work" -w /work -e VERSION=$(IMAGE_VERSION) debian:trixie ./build.sh $$arch || exit 1; \
	done

os-image: ## build the base image(s) (Ubuntu, Debian) of OS_LIST (default: ubuntu-26.04) for OS_ARCH (default: amd64 and arm64) in a privileged Debian container
	@for os in $(OS_LIST); do for arch in $(OS_ARCH); do \
		$(CONTAINER) run --rm --privileged \
			-v "$(CURDIR)/images/base:/work" -w /work -e VERSION=$(IMAGE_VERSION) debian:trixie ./build.sh $$arch $$os || exit 1; \
	done; done

rescue-test: ## boot the built rescue image for TEST_ARCH (default: this machine's) in QEMU and check it over SSH
	images/rescue/test-boot.sh $(TEST_ARCH)

freebsd-image: ## build the FreeBSD rescue image and the storage's files of the releases of FREEBSD_LIST (default: 15.1 and 14.5) for FREEBSD_ARCH (default: amd64 and arm64) in a Debian container without privileges
	@$(CONTAINER) run --rm -v "$(CURDIR)/images/freebsd:/work" -w /work -e VERSION=$(IMAGE_VERSION) debian:trixie \
		sh -c 'for release in $(FREEBSD_LIST); do for arch in $(FREEBSD_ARCH); do ./build.sh $$arch $$release || exit 1; done; done'

freebsd-test: ## boot the built FreeBSD rescue images of FREEBSD_LIST for TEST_ARCH (default: this machine's) in QEMU from a staged disk and check them over SSH (amd64: with UEFI and with BIOS, FIRMWARE=bios for one)
	@for release in $(FREEBSD_LIST); do images/freebsd/test-boot.sh $(TEST_ARCH) $$release || exit 1; done

freebsd-sources-test: ## check that the built FreeBSD files of FREEBSD_LIST for FREEBSD_ARCH go out with their source: src.txz as SHA256SUMS pins it, every package decided by images/freebsd/licenses.txt, and in packages-source.tar the port and every file of its distinfo for each package that asks for its source (no machine: bash, jq, tar, zstd)
	@for release in $(FREEBSD_LIST); do for arch in $(FREEBSD_ARCH); do images/freebsd/test-sources.sh $$arch $$release || exit 1; done; done

pxe-test: ## boot a machine of TEST_ARCH over the network in QEMU against ump pxe serve: rescue by MAC, unknown MACs (FIRMWARE=bios on amd64)
	images/test-pxe.sh $(TEST_ARCH)

pxe-install-test: ## install a machine of TEST_ARCH unattended in QEMU from ump pxe serve, the base image of OS (default: ubuntu-26.04), and a second installation the disk guard refuses (FIRMWARE=bios on amd64)
	images/test-pxe-install.sh $(TEST_ARCH)

freebsd-install-test: ## install FreeBSD on a machine of TEST_ARCH in QEMU with install/freebsd/install.sh, from the FreeBSD rescue image on staged disks: the refusals, the installation, the new system (LAYOUT=zfs-mirror or zfs-raidz: also without its first disk; PLAN=none, SERIALS=1, LEFT=12, UPLINK=dhcp, AGAIN=1, FIRMWARE=bios on amd64: see the script)
	images/freebsd/test-install.sh $(TEST_ARCH)

talos-test: ## install the Talos of TALOS_OS (default: talos-1.15), whose manifests images/talos/build.sh has made, on machines of TEST_ARCH in QEMU and start it: both firmwares, Hetzner Cloud, an older Talos, two disks as a mirror, installations that are broken off at each step, Debian over an old Talos too; all of it takes about 5 hours and 20 GB in /tmp (CASES="uefi bios" for some, STEPS=1/3 for a third of mirror-term and mirror-kill; see the script)
	images/test-talos.sh $(TALOS_OS) $(TEST_ARCH) $(CASES)

disks-test: ## run install.sh on a machine of TEST_ARCH in QEMU on disks that it has to refuse or to leave alone: a kept array named md0, one disk with two paths, LVM on RAID 1 installed again, a file system without a mount point, an image that is missing, a volume group on a chosen and on a kept disk, a copy of a chosen disk, a dead disk; and with a decision about the disks (needs go): beside a kept volume group, with swapped names, with a volume that was added after it, with the old system replaced and its data kept (OS, default debian-13; CASES="no-image two-paths" for some)
	ARCH=$(TEST_ARCH) images/test-disks.sh $(CASES)

keep-loop-test: ## run the keep-data looks and writes of install.sh on file systems in loop devices: what a look leaves of them, installations that fail half-way and the next ones (as root on Linux; else in a privileged container)
	CONTAINER=$(CONTAINER) images/test-keep-loop.sh

erase-test: ## erase disks of a machine of TEST_ARCH in QEMU with the library, and read them back with another program: with a discard, without one, with one that lies, with one that leaves something, cut off at every write, also over a mirror, the plug pulled, also right after the end, two callers (needs go; CASES="whole cut" for some, NODE for the disk of a Talos node)
	ARCH=$(TEST_ARCH) images/test-erase.sh $(CASES)

erase-loop-test: ## run install/erase.sh on loop devices in dash, bash and busybox: what is open on them closed first, what others use refused, a disk with a bad spot and one that hangs, cut off at every write, stopped (as root on Linux; else in a privileged container)
	CONTAINER=$(CONTAINER) images/test-erase-loop.sh $(CASES)

keep-data-test: ## reinstall machines of TEST_ARCH with their data kept (install.sh --keep-data) in QEMU: the loop test in the rescue system, LVM, md, LUKS, btrfs, ZFS, a second attempt, the refusals (OS, default ubuntu-26.04, over OLD_OS, default debian-13; FIRMWARE=bios on amd64: GPT and MBR)
	images/test-keep-data.sh $(TEST_ARCH)

upload: ## publish everything built (images, binaries, packages), the scripts and the profiles to UPLOAD_TARGET (s3://bucket, scp://host/path or file:///path)
	images/upload.sh

images/rescue/out/%/manifest.json:
	$(MAKE) rescue-image RESCUE_ARCH=$*

help: ## list the targets
	@awk -F ':.*## ' '/^[a-z-]+:.*## /{printf "  %-10s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
