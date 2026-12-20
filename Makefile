all: build
build install uninstall dev test-app export-import:
	@# Just shell out to make.go.
	go run ./internal/make $@ $(ARGS)
update-deps:
	# Update the versions of the direct dependencies in go.mod.
	go get capnproto.org/go/capnp/v3@latest
	go get github.com/go-acme/lego/v4@latest
	go get github.com/gobwas/ws@latest
	go get github.com/gorilla/mux@latest
	go get github.com/mattn/go-sqlite3@latest
	go get github.com/stretchr/testify@latest
	go get github.com/ulikunitz/xz@latest
	go get golang.org/x/crypto@latest
	go get golang.org/x/sys@latest
	# zenhack.net/go/util changed its module path upstream at commit
	# 66f5419c2aea (2023-10-05) to github.com/zenhack/go-util, so @latest
	# no longer resolves under the import path Tempest uses. Pin the last
	# revision that still declares zenhack.net/go/util.
	go get zenhack.net/go/util@v0.0.0-20230607025951-8b02fee814ae
	go get zenhack.net/go/tea@latest
	go get zenhack.net/go/websocket-capnp@latest
	# mongo-driver tracks the MongoDB 7 that current Sandstorm requires.
	# and clean up:
	go mod tidy
clean:
	cd c && $(MAKE) clean
	rm -rf _build
	rm -f \
		internal/server/embed/webui.wasm \
		c/config.h \
		internal/config/config.go
	find . \( -path ./.git -o -path ./_build -o -path ./node_modules \) -prune -o \
		-type f -name '*.capnp.go' -exec rm -f {} +
	find . \( -path ./.git -o -path ./_build -o -path ./node_modules \) -prune -o \
		-type f -name '*.cgr' -exec rm -f {} +
	find . -depth \
		\( -path ./.git -o -path './.git/*' -o -path ./_build -o -path './_build/*' \
		-o -path ./node_modules -o -path './node_modules/*' \) -o \
		-type d -empty -exec rmdir {} +
check: all test-app
	./scripts/doc-check.sh
	./scripts/check-fixmes.sh
	./scripts/run-tests.sh
	./scripts/run-wasm-tests.sh
	./scripts/run-js-tests.sh
	./scripts/run-e2e.sh
nuke: clean
	rm -f config.json

.PHONY: all configure build run check clean nuke install uninstall dev test-app export-import update-deps
