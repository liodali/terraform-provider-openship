# Pulumi provider build pipeline.
#
# The bridge WRAPS the OpenTofu provider (pulumi/provider/info.go) — resource
# behavior lives in internal/provider and is shared by both tools. This
# pipeline only packages it: schema → SDKs → versionize → plugin binary →
# verification.
#
#   make -f pulumi/Makefile schema     generate the Pulumi package schema and
#                                      stage it for embedding
#   make -f pulumi/Makefile sdks       TypeScript + Python + Go SDKs
#   make -f pulumi/Makefile versionize stamp VERSION into the SDK manifests
#                                      (tfgen emits placeholders)
#   make -f pulumi/Makefile plugin     the resource plugin binary (embeds schema)
#   make -f pulumi/Makefile verify     assert every artifact exists and carries
#                                      VERSION — release packaging must fail
#                                      loudly, never ship empty SDKs
#   make -f pulumi/Makefile all        sdks → plugin → versionize → verify
#
# VERSION is the plugin version (semver with a leading v, required by tfgen);
# keep it in step with the OpenTofu provider release it wraps.
VERSION ?= v0.0.0-dev
TFGEN := pulumi/dist/pulumi-tfgen-openship
PLUGIN := pulumi/dist/pulumi-resource-openship
SDK := pulumi/sdk
EMBED := pulumi/provider/cmd/pulumi-resource-openship
# Package manifests want semver WITHOUT the leading v.
NPM_VERSION := $(VERSION:v%=%)

.PHONY: schema versionize sdks plugin verify verify-plugin all clean

$(TFGEN): $(wildcard pulumi/provider/*.go)
	go build -o $(TFGEN) -ldflags "-X main.version=$(VERSION)" ./pulumi/cmd/pulumi-tfgen-openship

schema: $(TFGEN)
	# tfgen does NOT stamp the version into the schema (verified: the raw
	# output carries none) — inject it, then stage for the plugin embed and
	# the SDK zip. Pulumi package consumers require the schema to carry it.
	$(TFGEN) schema -o $(SDK)/schema
	python3 -c "import json; p='$(SDK)/schema/schema.json'; d=json.load(open(p)); d['version']='$(VERSION)'; json.dump(d, open(p,'w'), indent=1)"
	cp $(SDK)/schema/schema.json $(SDK)/schema/bridge-metadata.json $(EMBED)/

# tfgen emits version PLACEHOLDERS ("${VERSION}" in package.json, VERSION
# = "0.0.0" in setup.py) — stamp the real version into both. bin/package.json
# is the copy the compiled bin/*.js read at runtime (utilities.js resolves
# ./package.json relative to bin/ for getVersion), so it carries the release
# version too.
versionize: $(SDK)/nodejs/package.json
	python3 -c "import json; p='$(SDK)/nodejs/package.json'; d=json.load(open(p)); d['version']='$(NPM_VERSION)'; json.dump(d, open(p,'w'), indent=4)"
	python3 -c "import json; p='$(SDK)/nodejs/bin/package.json'; d=json.load(open(p)); d['version']='$(NPM_VERSION)'; json.dump(d, open(p,'w'), indent=4)"
	python3 -c "p='$(SDK)/python/setup.py'; s=open(p).read(); s=s.replace('VERSION = \"0.0.0\"', 'VERSION = \"$(NPM_VERSION)\"'); open(p,'w').write(s)"

sdks: schema
	# tfgen execs the pulumi CLI for SDK generation (pulumi package
	# gen-sdk) — without it the failure is a bare "executable file not
	# found in $$PATH". Fail with the fix instead.
	@command -v pulumi >/dev/null 2>&1 || { echo "FAIL: the pulumi CLI must be on PATH — tfgen delegates SDK generation to it. Install: curl -fsSL https://get.pulumi.com | sh"; exit 1; }
	# SDK languages read provider/cmd/pulumi-resource-openship/schema.json
	# relative to the working directory — run from pulumi/.
	cd pulumi && dist/pulumi-tfgen-openship nodejs -o sdk/nodejs
	cd pulumi && dist/pulumi-tfgen-openship python -o sdk/python
	cd pulumi && dist/pulumi-tfgen-openship go    -o sdk/go
	# RespectSchemaVersion selects the schema version for the emitted
	# registration code, but SdkVersion itself is emitted ZERO — the resource
	# modules would register as 1.0.0 and versioned typed references would
	# never deserialize into typed resources. Stamp the release version.
	python3 -c "p='$(SDK)/go/openship/internal/pulumiVersion.go'; s=open(p).read(); s=s.replace('var SdkVersion semver.Version = semver.Version{}', 'var SdkVersion semver.Version = semver.MustParse(\"$(NPM_VERSION)\")'); open(p,'w').write(s)"
	# tfgen emits SOURCES only: package.json has no entry point (main/types
	# are only added for Pulumi's own bundled SDK) and bin/ never exists, so
	# the package cannot load. Stamp the entry points, install deps, compile
	# with tsc, and mirror package.json into bin/ — the compiled utilities.js
	# reads ./package.json relative to bin/ for getVersion (and the engine
	# receives that version).
	python3 -c "import json; p='$(SDK)/nodejs/package.json'; d=json.load(open(p)); d['main']='bin/index.js'; d['types']='bin/index.d.ts'; json.dump(d, open(p,'w'), indent=4)"
	cd $(SDK)/nodejs && npm install --no-fund --no-audit --loglevel=error && npm run build
	cp $(SDK)/nodejs/package.json $(SDK)/nodejs/bin/package.json
	# tfgen emits code but not the go module: sdk/go/go.mod is maintained here
	# (module path fixed; the pulumi SDK require pinned to the root module's).
	printf 'module github.com/liodali/terraform-provider-openship/pulumi/sdk/go\n\ngo 1.25\n\nrequire github.com/pulumi/pulumi/sdk/v3 %s\n' "$$(go list -m -f '{{.Version}}' github.com/pulumi/pulumi/sdk/v3)" > $(SDK)/go/go.mod
	# Rust has no tfgen target; skipped by decision (no official Pulumi support).

plugin: schema
	go build -o $(PLUGIN) -ldflags "-X main.version=$(VERSION)" ./pulumi/provider/cmd/pulumi-resource-openship

verify: $(SDK)/nodejs/package.json
	@test -n "$(VERSION)" || { echo "FAIL: VERSION is not set"; exit 1; }
	case "$(VERSION)" in \
	  v*) ;; \
	  *) echo "FAIL: VERSION must start with 'v' (got '$(VERSION)')"; exit 1;; \
	esac
	test -f $(SDK)/schema/schema.json || { echo "FAIL: sdk/schema/schema.json missing"; exit 1; }
	test -f $(SDK)/schema/bridge-metadata.json || { echo "FAIL: sdk/schema/bridge-metadata.json missing"; exit 1; }
	python3 -c "import json,sys; got=json.load(open('$(SDK)/schema/schema.json')).get('version'); print('schema version:', got); sys.exit(0 if got == '$(VERSION)' else 1)"
	@echo "schema: version $(VERSION) OK"
	test -f $(SDK)/nodejs/package.json || { echo "FAIL: nodejs package.json missing"; exit 1; }
	test -f $(SDK)/nodejs/index.ts || { echo "FAIL: nodejs index.ts missing"; exit 1; }
	test -f $(SDK)/nodejs/provider.ts || { echo "FAIL: nodejs provider.ts missing"; exit 1; }
	test -f $(SDK)/nodejs/project.ts || { echo "FAIL: nodejs project.ts missing"; exit 1; }
	test -f $(SDK)/nodejs/service.ts || { echo "FAIL: nodejs service.ts missing"; exit 1; }
	test -f $(SDK)/nodejs/getServer.ts || { echo "FAIL: nodejs getServer.ts missing"; exit 1; }
	python3 -c "import json,sys; got=json.load(open('$(SDK)/nodejs/package.json')).get('version'); print('nodejs version:', got); sys.exit(0 if got == '$(NPM_VERSION)' else 1)"
	# The released package must LOAD: package.json carries the entry points
	# (tfgen omits main/types), the compiled bin/ exists, and the compiled
	# code finds bin/package.json (getVersion reads ./package.json relative
	# to bin/). Both runtime loads below are the exact package-root and
	# bin/index.js paths a consumer takes.
	python3 -c "import json,sys; d=json.load(open('$(SDK)/nodejs/package.json')); ok = d.get('main') == 'bin/index.js' and d.get('types') == 'bin/index.d.ts'; print('nodejs entry points:', d.get('main'), d.get('types')); sys.exit(0 if ok else 1)"
	test -f $(SDK)/nodejs/bin/index.js || { echo "FAIL: nodejs bin/index.js missing (tsc build did not run)"; exit 1; }
	test -f $(SDK)/nodejs/bin/package.json || { echo "FAIL: nodejs bin/package.json missing"; exit 1; }
	python3 -c "import json,sys; got=json.load(open('$(SDK)/nodejs/bin/package.json')).get('version'); print('nodejs bin version:', got); sys.exit(0 if got == '$(NPM_VERSION)' else 1)"
	cd $(SDK)/nodejs && node -e "const v = require('./bin/utilities.js').getVersion(); if (v !== '$(NPM_VERSION)') { console.error('FAIL: getVersion() returned ' + v); process.exit(1); }"
	cd $(SDK)/nodejs && node -e "require('.')"
	@echo "nodejs SDK: OK (loads, version $(NPM_VERSION))"
	test -f $(SDK)/python/setup.py || { echo "FAIL: python setup.py missing"; exit 1; }
	test -d $(SDK)/python/pulumi_openship || { echo "FAIL: python package dir missing"; exit 1; }
	test -f $(SDK)/python/pulumi_openship/project.py || { echo "FAIL: python project.py missing"; exit 1; }
	test -f $(SDK)/python/pulumi_openship/service.py || { echo "FAIL: python service.py missing"; exit 1; }
	python3 -c "import sys; s=open('$(SDK)/python/setup.py').read(); want='VERSION = \"$(NPM_VERSION)\"'; print('python version line present:', want in s); sys.exit(0 if want in s else 1)"
	@echo "python SDK: OK"
	test -f $(SDK)/go/go.mod || { echo "FAIL: go go.mod missing"; exit 1; }
	grep -q "^module github.com/liodali/terraform-provider-openship/pulumi/sdk/go" $(SDK)/go/go.mod || { echo "FAIL: go.mod has the wrong module path"; exit 1; }
	test -d $(SDK)/go/openship || { echo "FAIL: go openship package dir missing"; exit 1; }
	test -f $(SDK)/go/openship/provider.go || { echo "FAIL: go provider.go missing"; exit 1; }
	test -f $(SDK)/go/openship/service.go || { echo "FAIL: go service.go missing"; exit 1; }
	test -f $(SDK)/go/openship/project.go || { echo "FAIL: go project.go missing"; exit 1; }
	# The generated SDK must carry the RELEASE version, not the 1.0.0 fallback.
	grep -rq "semver.MustParse(\"$(NPM_VERSION)\")" $(SDK)/go/openship/ || { echo "FAIL: go SDK does not carry version $(NPM_VERSION)"; exit 1; }
	# Provider registration + typed reference loading: the version-identity
	# tests (tracked under pulumi/_overlay/ — the underscore keeps them out
	# of root-level `go build/vet/test ./...`; they only compile inside the
	# generated SDK) are copied into the generated
	# tree and run there — they assert the stamped SdkVersion is what the
	# package reports as its own version, the exact value init() registers
	# the resource modules with, and the version a 0.6.0 typed reference
	# must match to deserialize into typed resources.
	cp pulumi/_overlay/internal/sdk_version_identity_test.go $(SDK)/go/openship/internal/
	cp pulumi/_overlay/pulumi_state_reference_test.go $(SDK)/go/openship/
	cd $(SDK)/go && export PULUMI_RELEASE_VERSION="$(NPM_VERSION)" && go mod tidy && go test ./openship/... \
	  -run 'TestSdkVersionMatchesRelease|TestVersionedTypedReferenceSelection' && \
	  rm -f openship/internal/sdk_version_identity_test.go openship/pulumi_state_reference_test.go && go build ./...
	@echo "go SDK: OK (version $(VERSION), compiles)"

verify-plugin:
	test -f $(PLUGIN) || { echo "FAIL: plugin binary missing (run make plugin)"; exit 1; }
	grep -aq "$(VERSION)" $(PLUGIN) || { echo "FAIL: plugin binary does not embed $(VERSION)"; exit 1; }
	@echo "plugin binary: version $(VERSION) OK"

all: sdks plugin versionize verify

clean:
	rm -rf pulumi/dist pulumi/sdk
