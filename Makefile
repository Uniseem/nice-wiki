PYTHON ?= python3

.PHONY: check privacy summary docs gen build single test

check:
	$(PYTHON) scripts/check_docs.py
	$(PYTHON) scripts/check_i18n.py

privacy:
	$(PYTHON) scripts/check_docs.py --privacy-only

summary:
	$(PYTHON) scripts/check_docs.py --summary

docs:
	$(PYTHON) scripts/render_docs.py

gen:
	$(PYTHON) scripts/gen_code.py

GO_MODULES := libs/platform $(patsubst %/go.mod,%,$(wildcard modules/*/go.mod))

# 编译门槛（AGENTS“检查与记录”）：Go 代码记 implemented/verified 前必须通过。
build:
	@command -v go >/dev/null || { echo '未找到 go：把 Go 工具链目录加入 PATH（macOS Homebrew 默认 /opt/homebrew/bin）后重试'; exit 1; }
	@GOFLAGS=-mod=readonly go run ./scripts/checktry libs modules cmd
	@for m in $(GO_MODULES); do \
		(cd $$m && GOFLAGS=-mod=readonly go build ./... && GOFLAGS=-mod=readonly go vet ./... \
			&& out=$$(gofmt -l .) && test -z "$$out") || { echo "构建检查失败：$$m $$out"; exit 1; }; \
	done
	@GOFLAGS=-mod=readonly go build -o /dev/null ./cmd/nice-wiki && GOFLAGS=-mod=readonly go vet ./... && test -z "$$(gofmt -l cmd)"
	@echo 'Go 模块 build/vet/gofmt 通过；不代表业务验收'

single:
	$(PYTHON) scripts/build_single.py $(if $(OUTPUT),--output "$(OUTPUT)")

test:
	@for m in $(GO_MODULES); do \
		(cd $$m && GOFLAGS=-mod=readonly go test -p 2 ./...) || exit 1; \
	done
