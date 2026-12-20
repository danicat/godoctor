.PHONY: build test test-launcher validate-plugin install install-plugin clean

PLUGIN_DIR := $(HOME)/.gemini/config/plugins/godoctor

build:
	@go build -o bin/godoctor ./cmd/godoctor

test:
	@go test ./...

test-launcher:
	@node --test bin/launch.test.mjs

validate-plugin:
	@agy plugin validate --strict .

install:
	@./install.sh

install-plugin: build
	@mkdir -p "$(PLUGIN_DIR)/bin" "$(PLUGIN_DIR)/assets" "$(PLUGIN_DIR)/skills"
	@rm -rf "$(PLUGIN_DIR)/rules"
	@cp plugin.json "$(PLUGIN_DIR)/plugin.json"
	@cp mcp_config.json "$(PLUGIN_DIR)/mcp_config.json"
	@cp assets/logo.svg "$(PLUGIN_DIR)/assets/logo.svg"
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
