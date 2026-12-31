SHELL := /bin/bash
export GOCACHE := $(CURDIR)/.local/go-build
export npm_config_cache := $(CURDIR)/.local/npm
.PHONY: build assets test deploy verify
build: assets
	@mkdir -p bin
	@for arch in amd64 arm64; do \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags="-s -w" -o bin/vitalfork-linux-$$arch ./cmd/vitalfork || exit 1; \
	done
web/node_modules/.bin/esbuild: web/package-lock.json web/package.json
	cd web && npm ci --prefer-offline --no-audit --no-fund
	touch $@
assets: web/node_modules/.bin/esbuild
	cd web && npm run check && npm run build
test: build
	go vet ./...
	go test -count=1 -race ./...
	bash scripts/test-deploy.sh
deploy: build
	bash scripts/deploy.sh deploy
verify:
	bash scripts/deploy.sh verify
