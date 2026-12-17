# Ensure Make is run with bash shell as some syntax below is bash-specific
SHELL:=/usr/bin/env bash

.DEFAULT_GOAL:=help

#
# Go.
#
GO_VERSION ?= 1.26.0
GO_CONTAINER_IMAGE ?= docker.io/library/golang:$(GO_VERSION)
GOARCH ?= $(shell go env GOARCH)
GOOS ?= $(shell go env GOOS)
# Use GOPROXY environment variable if set
GOPROXY := $(shell go env GOPROXY)
ifeq ($(GOPROXY),)
GOPROXY := https://goproxy.cn,direct
endif
export GOPROXY

# Active module mode, as we use go modules to manage dependencies
#export GO111MODULE=on

# This option is for running docker manifest command
#export DOCKER_CLI_EXPERIMENTAL := enabled

#
# Directories.
#
# Full directory of where the Makefile resides
ROOT_DIR:=$(shell dirname $(realpath $(firstword $(MAKEFILE_LIST))))
#EXP_DIR := exp

TEST_DIR := test
TOOLS_DIR := hack/tools
#BIN_DIR := $(abspath $(TOOLS_DIR)/$(BIN_DIR))
E2E_FRAMEWORK_DIR := $(TEST_DIR)/framework
GO_INSTALL := ./hack/go_install.sh

# output
OUTPUT_DIR := $(abspath $(ROOT_DIR)/_output)
OUTPUT_BIN_DIR := $(OUTPUT_DIR)/bin
OUTPUT_TOOLS_DIR := $(OUTPUT_DIR)/tools
#ARTIFACTS ?= ${OUTPUT_DIR}/_artifacts

dirs := $(OUTPUT_DIR) $(OUTPUT_BIN_DIR) $(OUTPUT_TOOLS_DIR)

$(foreach dir, $(dirs), \
  $(if $(shell [ -d $(dir) ] && echo 1 || echo 0),, \
    $(shell mkdir -p $(dir)) \
  ) \
)

export PATH := $(abspath $(OUTPUT_BIN_DIR)):$(abspath $(OUTPUT_TOOLS_DIR)):$(PATH)

#
# Binaries.
#
# Note: Need to use abspath so we can invoke these from subdirectories
KUSTOMIZE_VER := v5.5.0
KUSTOMIZE_BIN := kustomize
KUSTOMIZE := $(abspath $(OUTPUT_TOOLS_DIR)/$(KUSTOMIZE_BIN)-$(KUSTOMIZE_VER))
KUSTOMIZE_PKG := sigs.k8s.io/kustomize/kustomize/v5

SETUP_ENVTEST_VER := v0.0.0-20240521074430-fbb7d370bebc
SETUP_ENVTEST_BIN := setup-envtest
SETUP_ENVTEST := $(abspath $(OUTPUT_TOOLS_DIR)/$(SETUP_ENVTEST_BIN)-$(SETUP_ENVTEST_VER))
SETUP_ENVTEST_PKG := sigs.k8s.io/controller-runtime/tools/setup-envtest

CONTROLLER_GEN_VER := v0.20.1
CONTROLLER_GEN_BIN := controller-gen
CONTROLLER_GEN := $(abspath $(OUTPUT_TOOLS_DIR)/$(CONTROLLER_GEN_BIN)-$(CONTROLLER_GEN_VER))
CONTROLLER_GEN_PKG := sigs.k8s.io/controller-tools/cmd/controller-gen

GOTESTSUM_VER := v1.6.4
GOTESTSUM_BIN := gotestsum
GOTESTSUM := $(abspath $(OUTPUT_TOOLS_DIR)/$(GOTESTSUM_BIN)-$(GOTESTSUM_VER))
GOTESTSUM_PKG := gotest.tools/gotestsum

HADOLINT_VER := v2.10.0
HADOLINT_FAILURE_THRESHOLD = warning

GOLANGCI_LINT_VER := $(shell cat .github/workflows/golangci-lint.yaml | grep [[:space:]]version | sed 's/.*version: //')
GOLANGCI_LINT_BIN := golangci-lint
GOLANGCI_LINT := $(abspath $(OUTPUT_TOOLS_DIR)/$(GOLANGCI_LINT_BIN)-$(GOLANGCI_LINT_VER))
GOLANGCI_LINT_PKG := github.com/golangci/golangci-lint/v2/cmd/golangci-lint

GORELEASER_VER := v2.5.1
GORELEASER_BIN := goreleaser
GORELEASER := $(abspath $(OUTPUT_TOOLS_DIR)/$(GORELEASER_BIN)-$(GORELEASER_VER))
GORELEASER_PKG := github.com/goreleaser/goreleaser/v2

#
# Docker.
#
DOCKERCMD ?= $(shell which docker)
DOCKER_BUILD_ENV = DOCKER_BUILDKIT=1
DOCKER_BUILD ?= $(DOCKER_BUILD_ENV) $(DOCKERCMD) buildx build
PLATFORM ?= linux/amd64,linux/arm64
DOCKER_OUT_TYPE ?= --push
DOCKER_PUSH ?= $(DOCKER_BUILD) --platform $(PLATFORM) $(DOCKER_OUT_TYPE)

# Define Docker related variables. Releases should modify and double check these vars.
REGISTRY ?= docker.io/kubespheredev

# capkk
CAPKK_CONTROLLER_IMG_NAME ?= capkk-controller-manager
CAPKK_CONTROLLER_IMG ?= $(REGISTRY)/$(CAPKK_CONTROLLER_IMG_NAME)
# controller-manager
KK_CONTROLLER_IMG_NAME ?= kk-controller-manager
KK_CONTROLLER_IMG ?= $(REGISTRY)/$(KK_CONTROLLER_IMG_NAME)
# executor
KK_EXECUTOR_IMG_NAME ?= kk-executor
KK_EXECUTOR_IMG ?= $(REGISTRY)/$(KK_EXECUTOR_IMG_NAME)
EXECUTOR_IMAGE_PULLPOLICY ?= IfNotPresent
EXECUTOR_VERBOSE ?=

# It is set by Prow GIT_TAG, a git-based tag of the form vYYYYMMDD-hash, e.g., v20210120-v0.3.10-308-gc61521971

TAG ?= dev

# Set build time variables including version details
LDFLAGS := $(shell hack/version.sh)
CURRENT_BRANCH ?= $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo dev)
SANITIZED_BRANCH ?= $(shell printf '%s' '$(CURRENT_BRANCH)' | sed -E 's/[^0-9A-Za-z.-]+/-/g; s/^-+//; s/-+$$//')
DEV_GIT_VERSION ?= v0.0.0-$(if $(SANITIZED_BRANCH),$(SANITIZED_BRANCH),dev)
DEV_LDFLAGS := $(shell GIT_VERSION=$(DEV_GIT_VERSION) hack/version.sh)
# Set kk build tags
#BUILDTAGS = exclude_graphdriver_devicemapper exclude_graphdriver_btrfs containers_image_openpgp
BUILDTAGS ?= builtin
#.PHONY: all
#all: test managers

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} /^[0-9A-Za-z_-]+:.*?##/ { printf "  \033[36m%-45s\033[0m %s\n", $$1, $$2 } /^\$$\([0-9A-Za-z_-]+\):.*?##/ { gsub("_","-", $$1); printf "  \033[36m%-45s\033[0m %s\n", tolower(substr($$1, 3, length($$1)-7)), $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

## --------------------------------------
## Generate / Manifests
## --------------------------------------:

##@ generate:

.PHONY: generate
generate: generate-go-deepcopy generate-manifests-capkk generate-modules generate-goimports ## Run all generate-manifests-*, generate-go-deepcopy-* targets

.PHONY: generate-go-deepcopy
generate-go-deepcopy: $(CONTROLLER_GEN) ## Generate deepcopy object
	$(MAKE) clean-generated-deepcopy SRC_DIRS="./api/"
	@$(CONTROLLER_GEN) \
		object:headerFile=./hack/boilerplate.go.txt \
		paths=./api/...

.PHONY: generate-manifests-capkk
CAPKK_EXECUTOR_ENV := select(.kind == "Deployment" and (.metadata.name == "capkk-controller-manager" or .metadata.name == "kk-controller-manager")) | .spec.template.spec.containers[] | select(.name == "controller-manager") | .env[]
CAPKK_WEBHOOKS := select((.kind == "MutatingWebhookConfiguration" and .metadata.name == "default-capkk") or (.kind == "ValidatingWebhookConfiguration" and .metadata.name == "validate-capkk"))
# Keep the checked-in upstream Inventory and Playbook CRDs when refreshing the infrastructure schemas.
generate-manifests-capkk: $(CONTROLLER_GEN) $(KUSTOMIZE) ## Generate CAPKK CRDs, webhooks, controller RBAC and clusterctl components.
	@set -euo pipefail; \
		if [[ -z '$(strip $(KK_EXECUTOR_IMG))' || -z '$(strip $(TAG))' ]]; then \
			echo 'KK_EXECUTOR_IMG and TAG are required' >&2; exit 1; \
		fi; \
		tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
		cp -R config/capkk "$$tmp/capkk"; \
		$(CONTROLLER_GEN) paths=./api/capkk/... crd output:crd:dir="$$tmp/capkk/crds"; \
		$(CONTROLLER_GEN) 'paths=./pkg/controllers/core/...;./pkg/controllers/infrastructure/...' \
			webhook output:webhook:dir="$$tmp/capkk/webhook"; \
		$(CONTROLLER_GEN) paths=./pkg/controllers/infrastructure/... \
			rbac:roleName=capkk-controller-manager output:rbac:dir="$$tmp"; \
		mv "$$tmp/role.yaml" "$$tmp/capkk/rbac/capkk-controller-manager-role.yaml"; \
		$(CONTROLLER_GEN) paths=./pkg/controllers/core/... \
			rbac:roleName=kk-controller-manager output:rbac:dir="$$tmp"; \
		yq eval 'del(.rules[] | select(.apiGroups[0] == "coordination.k8s.io" and .resources[0] == "leases"))' \
			"$$tmp/role.yaml" > "$$tmp/capkk/rbac/kk-controller-manager-role.yaml"; \
		(cd "$$tmp/capkk" && $(KUSTOMIZE) edit set image \
			'capkk-controller-manager-image=$(CAPKK_CONTROLLER_IMG):$(TAG)' \
			'kk-controller-manager-image=$(KK_CONTROLLER_IMG):$(TAG)'); \
		export RELEASE_EXECUTOR_IMAGE='$(KK_EXECUTOR_IMG):$(TAG)' \
			RELEASE_EXECUTOR_PULL_POLICY='$(EXECUTOR_IMAGE_PULLPOLICY)' RELEASE_EXECUTOR_VERBOSE='$(EXECUTOR_VERBOSE)'; \
		render='($(CAPKK_EXECUTOR_ENV) | select(.name == "EXECUTOR_IMAGE") | .value) = strenv(RELEASE_EXECUTOR_IMAGE)'; \
		render="$$render | "'($(CAPKK_EXECUTOR_ENV) | select(.name == "EXECUTOR_IMAGE_PULLPOLICY") | .value) = strenv(RELEASE_EXECUTOR_PULL_POLICY)'; \
		render="$$render | "'($(CAPKK_EXECUTOR_ENV) | select(.name == "EXECUTOR_VERBOSE") | .value) = strenv(RELEASE_EXECUTOR_VERBOSE)'; \
		$(KUSTOMIZE) build "$$tmp/capkk" | yq eval "$$render" \
			> "$$tmp/infrastructure-components.yaml"; \
		for setting in EXECUTOR_IMAGE EXECUTOR_IMAGE_PULLPOLICY EXECUTOR_VERBOSE; do \
			case "$$setting" in \
				EXECUTOR_IMAGE) expected="$$RELEASE_EXECUTOR_IMAGE" ;; \
				EXECUTOR_IMAGE_PULLPOLICY) expected="$$RELEASE_EXECUTOR_PULL_POLICY" ;; \
				EXECUTOR_VERBOSE) expected="$$RELEASE_EXECUTOR_VERBOSE" ;; \
			esac; \
			managers=$$(SETTING="$$setting" EXPECTED="$$expected" yq eval-all -r \
				'[.metadata.name as $$manager | $(CAPKK_EXECUTOR_ENV) | select(.name == strenv(SETTING) and .value == strenv(EXPECTED)) | $$manager] | sort | join("\n")' \
				"$$tmp/infrastructure-components.yaml"); \
			if [[ "$$managers" != $$'capkk-controller-manager\nkk-controller-manager' ]]; then \
				echo "$$setting was not rendered for both controller managers" >&2; exit 1; \
			fi; \
		done; \
		webhooks=$$(yq eval-all -r \
			'[$(CAPKK_WEBHOOKS) | select(.metadata.annotations."cert-manager.io/inject-ca-from" == "capkk-system/capkk-serving-cert") | .metadata.name] | sort | join("\n")' \
			"$$tmp/infrastructure-components.yaml"); \
		if [[ "$$webhooks" != $$'default-capkk\nvalidate-capkk' ]]; then \
			echo 'CA injection was not rendered for both CAPKK webhook configurations' >&2; exit 1; \
		fi; \
		if [[ -d config/capkk/crds ]]; then mv config/capkk/crds "$$tmp/previous-crds"; fi; \
		if ! mv "$$tmp/capkk/crds" config/capkk/crds; then \
			if [[ -d "$$tmp/previous-crds" ]]; then mv "$$tmp/previous-crds" config/capkk/crds; fi; \
			exit 1; \
		fi; \
		mv "$$tmp/capkk/webhook/manifests.yaml" config/capkk/webhook/manifests.yaml; \
		mv "$$tmp/capkk/rbac/capkk-controller-manager-role.yaml" "$$tmp/capkk/rbac/kk-controller-manager-role.yaml" config/capkk/rbac/; \
		mv "$$tmp/infrastructure-components.yaml" config/capkk/release/infrastructure-components.yaml

.PHONY: generate-modules
generate-modules: ## Run go work sync to ensure workspace modules are up to date
	@go work sync
.PHONY: generate-goimports
generate-goimports:  ## Format all import, `goimports` is required.
	@hack/update-goimports.sh

## --------------------------------------
## Lint / Verify
## --------------------------------------

##@ lint and verify:

.PHONY: lint
lint: $(GOLANGCI_LINT) ## Lint the codebase
	@$(GOLANGCI_LINT) run -v $(GOLANGCI_LINT_EXTRA_ARGS)
	@if find $(TEST_DIR) -name '*.go' | grep -q .; then \
		cd $(TEST_DIR); $(GOLANGCI_LINT) run -v $(GOLANGCI_LINT_EXTRA_ARGS); \
	fi

.PHONY: verify-dockerfiles
verify-dockerfiles:
	@./hack/ci-lint-dockerfiles.sh $(HADOLINT_VER) $(HADOLINT_FAILURE_THRESHOLD)

ALL_VERIFY_CHECKS ?= modules gen goimports releaser capkk-release

.PHONY: verify
verify: $(addprefix verify-,$(ALL_VERIFY_CHECKS))  ## Run all verify-* targets

.PHONY: verify-capkk-release
verify-capkk-release: ## Check CAPKK chart and clusterctl release inputs.
	@./hack/verify-capkk-release.sh

.PHONY: verify-modules
verify-modules:  ## Verify go modules are up to date
	@if !(git diff --quiet HEAD -- go.sum go.mod $(TOOLS_DIR)/go.mod $(TOOLS_DIR)/go.sum $(TEST_DIR)/go.mod $(TEST_DIR)/go.sum); then \
		git diff; \
		echo "go module files are out of date"; exit 1; \
	fi
	@if (find . -name 'go.mod' | xargs -n1 grep -q -i 'k8s.io/client-go.*+incompatible'); then \
		find . -name "go.mod" -exec grep -i 'k8s.io/client-go.*+incompatible' {} \; -print; \
		echo "go module contains an incompatible client-go version"; exit 1; \
	fi

.PHONY: verify-gen
verify-gen:  ## Verify go generated files are up to date
	@if !(git diff --quiet HEAD); then \
		git diff; \
		echo "generated files are out of date, run make generate"; exit 1; \
	fi

.PHONY: verify-goimports
verify-goimports: ## Verify go imports
	@hack/verify-goimports.sh

.PHONY: verify-releaser
verify-releaser: $(GORELEASER) ## Verify goreleaser
	@$(GORELEASER) check

## --------------------------------------
## Binaries
## --------------------------------------

##@ build:

.PHONY: kk
kk: ## build kk binary
	@CGO_ENABLED=0 GOARCH=$(GOARCH) GOOS=$(GOOS) go build -trimpath -tags "$(BUILDTAGS)" -ldflags "$(LDFLAGS)" -o $(OUTPUT_BIN_DIR)/kk cmd/kk/kubekey.go

.PHONY: build-kk-dev
build-kk-dev: ## build kk binary with a branch-based dev version when no git tag is available
	@CGO_ENABLED=0 GOARCH=$(GOARCH) GOOS=$(GOOS) go build -trimpath -tags "$(BUILDTAGS)" -ldflags "$(DEV_LDFLAGS)" -o $(OUTPUT_BIN_DIR)/kk cmd/kk/kubekey.go

.PHONY: kk-releaser
kk-releaser: $(GORELEASER) ## build releaser in dist. it will show in https://github.com/kubesphere/kubekey/releases
	@LDFLAGS=$(bash ./hack/version.sh) $(GORELEASER) release --clean --skip validate --skip publish

.PHONY: docker-push ## build and push all images
docker-push: docker-push-kk-executor docker-push-kk-controller-manager docker-push-capkk-controller-manager

.PHONY: docker-push-kk-executor
docker-push-kk-executor: ## Build the docker image for kk-executor
	@$(DOCKER_PUSH) \
		--build-arg builder_image=$(GO_CONTAINER_IMAGE) \
		--build-arg goproxy=$(GOPROXY) \
		--build-arg ldflags="$(LDFLAGS)" --build-arg build_tags="" \
		-f build/kk/Dockerfile -t $(KK_EXECUTOR_IMG):$(TAG) .

.PHONY: docker-push-kk-controller-manager
docker-push-kk-controller-manager: ## Build the docker image for kk-controller-manager
	@$(DOCKER_PUSH) \
		--build-arg builder_image=$(GO_CONTAINER_IMAGE) \
		--build-arg goproxy=$(GOPROXY) \
		--build-arg ldflags="$(LDFLAGS)" --build-arg build_tags="builtin" \
		-f build/controller-manager/Dockerfile -t $(KK_CONTROLLER_IMG):$(TAG) .

.PHONY: docker-push-capkk-controller-manager
docker-push-capkk-controller-manager: ## Build the docker image for capkk-controller-manager
	@$(DOCKER_PUSH) \
		--build-arg builder_image=$(GO_CONTAINER_IMAGE) \
		--build-arg goproxy=$(GOPROXY) \
		--build-arg ldflags="$(LDFLAGS)" --build-arg build_tags="clusterapi" \
		-f build/controller-manager/Dockerfile -t $(CAPKK_CONTROLLER_IMG):$(TAG) .

## --------------------------------------
## Deployment
## --------------------------------------

##@ deployment

.PHONY: helm-package
helm-package: ## Package the CAPKK Helm chart.
	@helm package config/capkk/chart -d $(OUTPUT_DIR)

## --------------------------------------
## Testing
## --------------------------------------

##@ test:

.PHONY: test
test: $(SETUP_ENVTEST) ## Run unit and integration tests
	@KUBEBUILDER_ASSETS="$(KUBEBUILDER_ASSETS)" go test ./... ./api/... $(TEST_ARGS)

.PHONY: test-verbose
test-verbose: ## Run unit and integration tests with verbose flag
	@$(MAKE) test TEST_ARGS="$(TEST_ARGS) -v"

## --------------------------------------
## Cleanup / Verification
## --------------------------------------

##@ clean:

.PHONY: clean
clean: clean-output clean-generated-deepcopy clean-crds-capkk ## Remove all generated files

.PHONY: clean-output
clean-output: ## Remove all generated binaries
	@rm -rf $(OUTPUT_DIR)

.PHONY: clean-crds-capkk
clean-crds-capkk: ## Remove the generated infrastructure CRDs.
	@rm -f ./config/capkk/crds/infrastructure.cluster.x-k8s.io_*.yaml

#.PHONY: clean-release-git
#clean-release-git: ## Restores the git files usually modified during a release
#	git restore ./*manager_image_patch.yaml ./*manager_pull_policy.yaml
#
#.PHONY: clean-generated-yaml
#clean-generated-yaml: ## Remove files generated by conversion-gen from the mentioned dirs. Example SRC_DIRS="./api/v1beta1"
#	(IFS=','; for i in $(SRC_DIRS); do find $$i -type f -name '*.yaml' -exec rm -f {} \;; done)
#
.PHONY: clean-generated-deepcopy
clean-generated-deepcopy: ## Remove files generated by conversion-gen from the mentioned dirs. Example SRC_DIRS="./api/v1beta1"
	@(IFS=','; for i in $(SRC_DIRS); do find $$i -type f -name 'zz_generated.deepcopy*' -exec rm -f {} \;; done)

## --------------------------------------
## Hack / Tools
## --------------------------------------

##@ hack/tools:

$(CONTROLLER_GEN): # Build controller-gen into tools folder.
	@if [ ! -f $(CONTROLLER_GEN) ]; then \
		CGO_ENABLED=0 GOBIN=$(OUTPUT_TOOLS_DIR) $(GO_INSTALL) $(CONTROLLER_GEN_PKG) $(CONTROLLER_GEN_BIN) $(CONTROLLER_GEN_VER); \
	fi

$(GOTESTSUM): # Build gotestsum into tools folder.
	@if [ ! -f $(GOTESTSUM) ]; then \
		CGO_ENABLED=0 GOBIN=$(OUTPUT_TOOLS_DIR) $(GO_INSTALL) $(GOTESTSUM_PKG) $(GOTESTSUM_BIN) $(GOTESTSUM_VER); \
	fi

$(KUSTOMIZE): # Build kustomize into tools folder.
	@if [ ! -f $(KUSTOMIZE) ]; then \
		CGO_ENABLED=0 GOBIN=$(OUTPUT_TOOLS_DIR) $(GO_INSTALL) $(KUSTOMIZE_PKG) $(KUSTOMIZE_BIN) $(KUSTOMIZE_VER); \
	fi

$(SETUP_ENVTEST): # Build setup-envtest into tools folder.
	if [ ! -f $(SETUP_ENVTEST) ]; then \
		CGO_ENABLED=0 GOBIN=$(OUTPUT_TOOLS_DIR) $(GO_INSTALL) $(SETUP_ENVTEST_PKG) $(SETUP_ENVTEST_BIN) $(SETUP_ENVTEST_VER); \
	fi

$(GOLANGCI_LINT): # Build golangci-lint into tools folder.
	@if [ ! -f $(GOLANGCI_LINT) ]; then \
		CGO_ENABLED=0 GOBIN=$(OUTPUT_TOOLS_DIR) $(GO_INSTALL) $(GOLANGCI_LINT_PKG) $(GOLANGCI_LINT_BIN) $(GOLANGCI_LINT_VER); \
	fi

$(GORELEASER): # Build goreleaser into tools folder.
	@if [ ! -f $(GORELEASER) ]; then \
		CGO_ENABLED=0 GOBIN=$(OUTPUT_TOOLS_DIR) $(GO_INSTALL) $(GORELEASER_PKG) $(GORELEASER_BIN) $(GORELEASER_VER); \
	fi
