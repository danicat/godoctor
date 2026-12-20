.PHONY: build ui test test-ui test-launcher validate-plugin install install-plugin clean

PLUGIN_DIR := $(HOME)/.gemini/config/plugins/godoctor
UI_SOURCES := $(shell find ui/src -type f) ui/build.mjs ui/package.json

internal/mcpapp/dist/app.html: $(UI_SOURCES)
	@if [ ! -d ui/node_modules ]; then (cd ui && npm ci); fi
	@cd ui && npm run build

ui:
	@if [ ! -d ui/node_modules ]; then (cd ui && npm ci); fi
	@cd ui && npm run build

build: internal/mcpapp/dist/app.html
	@go build -o bin/godoctor ./cmd/godoctor

test: internal/mcpapp/dist/app.html
	@go test ./...

test-ui: internal/mcpapp/dist/app.html
	@cd ui && npm run smoke

test-launcher:
	@node --test bin/launch.test.mjs

validate-plugin:
	@agy plugin validate --strict .

install:
	@./install.sh

install-plugin: ui build
	@mkdir -p "$(PLUGIN_DIR)/bin" "$(PLUGIN_DIR)/assets" "$(PLUGIN_DIR)/rules" "$(PLUGIN_DIR)/skills"
	@cp plugin.json "$(PLUGIN_DIR)/plugin.json"
	@cp mcp_config.json "$(PLUGIN_DIR)/mcp_config.json"
	@cp assets/logo.svg "$(PLUGIN_DIR)/assets/logo.svg"
	@cp rules/AGENTS.md "$(PLUGIN_DIR)/rules/AGENTS.md"
	@rm -rf "$(PLUGIN_DIR)/skills/godoctor"
	@cp -R skills/godoctor "$(PLUGIN_DIR)/skills/godoctor"
	@cp bin/launch.mjs "$(PLUGIN_DIR)/bin/launch.mjs"
	@chmod +x "$(PLUGIN_DIR)/bin/launch.mjs"
	@cp bin/godoctor "$(PLUGIN_DIR)/bin/godoctor.tmp"
	@chmod +x "$(PLUGIN_DIR)/bin/godoctor.tmp"
	@mv -f "$(PLUGIN_DIR)/bin/godoctor.tmp" "$(PLUGIN_DIR)/bin/godoctor"
	@echo "Installed GoDoctor plugin to $(PLUGIN_DIR)"

clean:
	@rm -f bin/godoctor bin/godoctor.exe
