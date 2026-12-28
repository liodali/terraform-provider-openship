# Pulumi provider build pipeline.
#
# The bridge WRAPS the OpenTofu provider (pulumi/provider/info.go) — resource
# behavior lives in internal/provider and is shared by both tools. This
# pipeline only packages it: schema → SDKs → plugin binary.
#
#   make -f pulumi/Makefile schema   generate the Pulumi package schema and
#                                    stage it for embedding
#   make -f pulumi/Makefile sdks     TypeScript + Python + Go SDKs
#   make -f pulumi/Makefile plugin   the resource plugin binary (embeds schema)
#   make -f pulumi/Makefile all      schema → sdks → plugin
#
# VERSION is the plugin version (semver, required by tfgen); keep it in step
# with the OpenTofu provider release it wraps.
VERSION ?= v0.0.0-dev
TFGEN := pulumi/dist/pulumi-tfgen-openship
PLUGIN := pulumi/dist/pulumi-resource-openship
SDK := pulumi/sdk
EMBED := pulumi/provider/cmd/pulumi-resource-openship

.PHONY: schema sdks plugin all clean

$(TFGEN): $(wildcard pulumi/provider/*.go)
	go build -o $(TFGEN) -ldflags "-X main.version=$(VERSION)" ./pulumi/cmd/pulumi-tfgen-openship

schema: $(TFGEN)
	$(TFGEN) schema -o $(SDK)/schema
	python3 -c "import json; p='$(SDK)/schema/schema.json'; d=json.load(open(p)); d['version']='$(VERSION)'; json.dump(d, open(p,'w'), indent=1)"
	cp $(SDK)/schema/schema.json $(SDK)/schema/bridge-metadata.json $(EMBED)/

sdks: schema
	# SDK languages read provider/cmd/pulumi-resource-openship/schema.json
	# relative to the working directory — run from pulumi/.
	cd pulumi && dist/pulumi-tfgen-openship nodejs -o sdk/nodejs
	cd pulumi && dist/pulumi-tfgen-openship python -o sdk/python
	cd pulumi && dist/pulumi-tfgen-openship go    -o sdk/go
	# sdk/schema/schema.json ships with the release: the package schema
	# artifact (docs, inspection, schema-driven consumers).

plugin:
	go build -o $(PLUGIN) -ldflags "-X main.version=$(VERSION)" ./pulumi/provider/cmd/pulumi-resource-openship

all: sdks plugin

clean:
	rm -rf pulumi/dist pulumi/sdk
