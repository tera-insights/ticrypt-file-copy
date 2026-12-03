# Copyright 2024 Tera Insights, LLC. All rights reserved.

## Do not modify; this is maintained by a Github Action. 
VERSION := $(shell grep 'current_version =' .bumpversion.toml | sed 's/^[[:space:]]*current_version = //'| tr -d '"')
VERSION_WO_DASHES = $(subst -,.,$(VERSION))

GOLANG_PKG := github.com/tera-insights/ticrypt-file-copy
GOTAGS_TEST := -gcflags="all=-N -l" -tags no_openssl
GOTAGS := -tags no_openssl
GO_LDFLAGS = -ldflags '-X "main.Version=$(VERSION)" -X "main.BuildDate=$(shell date -u +"%Y-%m-%dT%H:%M:%SZ")" -X "main.GitHash=$(shell git rev-parse HEAD)" $(GO_EXTRA_LDFLAGS)'

## Building
clean:
	rm -rf bin

bin/: clean
	mkdir -p bin/

bin/debug/: clean
	mkdir -p bin/debug/

bin/ticrypt-file-copy: bin/
	go build $(GO_LDFLAGS) $(GOTAGS) -o bin/ticp $(GOLANG_PKG)

bin/debug/ticrypt-file-copy: bin/debug/
	go build $(GO_LDFLAGS) $(GOTAGS_TEST) -o bin/debug/ticp $(GOLANG_PKG)

build: bin/ticrypt-file-copy

build_debug: bin/debug/ticrypt-file-copy

## Installation

install: build
	cp bin/ticp /usr/local/bin/ticp
	mkdir -p /etc/ticp
	cp config/ticp.conf /etc/ticp/ticp.conf

## Testing
test:
	go test ./...

## Packaging: an RPM of the ticp daemon (package/ticp.spec.in), for the backend's RPM repository.
## Its version is current_version in .bumpversion.toml; a pre-release version is not packaged.
NAME      := ticp
RELEASE   := $(shell sed -n 's/^Release:[[:space:]]*//p' package/$(NAME).spec.in)
ARCH      := x86_64
BUILDDIR  ?= build
BUILD     := $(abspath $(BUILDDIR))
TARBALL   := $(BUILD)/$(NAME)-$(VERSION).tar.gz
SPEC      := $(BUILD)/$(NAME).spec
RPMDIR    := $(BUILD)/rpms
RPMFILE   := $(RPMDIR)/$(NAME)-$(VERSION)-$(RELEASE).$(ARCH).rpm
RPMBUILD  := rpmbuild --define "_topdir $(BUILD)/rpmbuild" --define "_sourcedir $(BUILD)"
# `make rpm-container`: the Rocky Linux release whose container builds the RPM. The binary links
# the C library dynamically (cgo), so build on the oldest release in use: an EL 8 build also runs
# on EL 9 and 10. The container is x86_64; build on an x86_64 host.
EL        ?= 8
IMAGE     ?= docker.io/rockylinux/rockylinux:$(EL)
CONTAINER ?= $(shell command -v podman || command -v docker)
GO_VERSION ?= $(shell sed -n 's/^go //p' go.mod)
# `make sign`: the GPG key to sign with. Empty uses %_gpg_name from ~/.rpmmacros.
GPG_NAME  ?=
# `make publish`: the RPM repository the backend and VM controller RPMs go to
# (scripts/publish.sh in ticrypt-scala)
REPO_HOST ?= root@tiedge.terainsights.net
REPO_DIR  ?= /var/www/sites/repo

.PHONY: test dist spec rpm rpm-container sign check-signed publish rpm-path

# Source tarball of the files tracked by git, including uncommitted changes to them
# (`git stash create` records those without touching the stash)
dist:
	mkdir -p $(BUILD)
	tree=$$(git stash create); git archive --prefix=$(NAME)-$(VERSION)/ -o $(TARBALL) $${tree:-HEAD}

# The spec with the version filled in. Stops on a pre-release version (RPM versions have no "-")
# and when the %changelog has no entry for this version, so every release has notes.
spec:
	@case "$(VERSION)" in *-*) echo "ERROR: $(VERSION) is a pre-release version; set a release in .bumpversion.toml" >&2; exit 1 ;; esac
	@grep -q '^\* .* - $(subst .,\.,$(VERSION))-' package/$(NAME).spec.in || \
		{ echo "ERROR: add a %changelog entry for $(VERSION) to package/$(NAME).spec.in" >&2; exit 1; }
	mkdir -p $(BUILD)
	sed 's|@VERSION@|$(VERSION)|' package/$(NAME).spec.in > $(SPEC)

# Build the RPM on this machine (needs rpm-build, gcc and go)
rpm: dist spec
	$(RPMBUILD) -bb $(SPEC)
	mkdir -p $(RPMDIR)
	cp $(BUILD)/rpmbuild/RPMS/$(ARCH)/$(notdir $(RPMFILE)) $(RPMDIR)/
	@echo "Built $(RPMFILE)"

# Build the RPM in a clean Rocky Linux container with Go $(GO_VERSION) (go.mod's), like the
# backend's scripts/build_rpm_platform-docker.sh. Needs podman or docker and internet access.
rpm-container: dist spec
	@test -n "$(CONTAINER)" || { echo "ERROR: install podman or docker" >&2; exit 1; }
	$(CONTAINER) run --rm --platform linux/amd64 -v "$(BUILD):/build:z" $(IMAGE) bash -euo pipefail -c '\
		dnf install -y -q gcc rpm-build make tar gzip findutils /usr/lib/rpm/macros.d/macros.systemd >/dev/null; \
		curl -fsSL https://go.dev/dl/go$(GO_VERSION).linux-amd64.tar.gz | tar -C /usr/local -xz; \
		export PATH=/usr/local/go/bin:$$PATH GOTOOLCHAIN=local; \
		rpmbuild --define "_topdir /tmp/rpmbuild" --define "_sourcedir /build" -bb /build/$(NAME).spec; \
		mkdir -p /build/rpms; \
		cp /tmp/rpmbuild/RPMS/$(ARCH)/$(notdir $(RPMFILE)) /build/rpms/; \
		chown -R --reference=/build /build/rpms'
	@echo "Built $(RPMFILE)"

# Sign the RPM with GPG, like the backend's scripts/build_rpm.sh. Needs rpm-sign and the
# signing key in your GPG keyring.
sign:
	@test -f $(RPMFILE) || { echo "ERROR: $(RPMFILE) not found. Run make rpm-container first." >&2; exit 1; }
	rpmsign $(if $(GPG_NAME),--define "_gpg_name $(GPG_NAME)") --addsign $(RPMFILE)
	@$(MAKE) -s --no-print-directory check-signed

# Reads the signature tag rather than parsing `rpm -qi`, where rpm 6 prints the signature on the
# line after "Signature   :"
check-signed:
	@test -f $(RPMFILE) || { echo "ERROR: $(RPMFILE) not found. Run make rpm-container first." >&2; exit 1; }
	@sig=$$(rpm -qp --qf '%{RSAHEADER:pgpsig}' $(RPMFILE) 2>/dev/null); \
	if [ -z "$$sig" ] || [ "$$sig" = "(none)" ]; then \
		echo "ERROR: $(notdir $(RPMFILE)) is not signed. Run make sign first." >&2; exit 1; \
	fi; \
	echo "$(notdir $(RPMFILE)) is signed: $$sig"

# Copy the signed RPM to the RPM repository and refresh its metadata, like the backend's
# scripts/publish.sh. Never replaces an RPM that is already there.
publish: check-signed
	@status=0; ssh $(REPO_HOST) test -e "$(REPO_DIR)/$(notdir $(RPMFILE))" || status=$$?; \
	case $$status in \
		0) echo "ERROR: $(notdir $(RPMFILE)) is already in $(REPO_HOST):$(REPO_DIR). Bump current_version in .bumpversion.toml." >&2; exit 1 ;; \
		1) ;; \
		*) echo "ERROR: could not check $(REPO_HOST):$(REPO_DIR)" >&2; exit 1 ;; \
	esac
	scp $(RPMFILE) $(REPO_HOST):$(REPO_DIR)/
	ssh $(REPO_HOST) "createrepo --update $(REPO_DIR)"

# Path of the RPM for this version
rpm-path:
	@echo $(RPMFILE)