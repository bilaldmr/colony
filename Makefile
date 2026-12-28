BIN    := bin/colony
# A pinned image from internal/kernel/images.yaml, which Dependabot bumps.
image = $(shell awk '/^$(1):/ { on = 1; next } on && $$1 == "image:" { print $$2; exit }' internal/kernel/images.yaml)
CHART  := deploy/helm/colony
# The version colony version prints: the tag on a release, else the commit.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
ARCH   ?= $(shell go env GOARCH)
MODULES := ./internal/kernel/... ./internal/codebase/... ./internal/site/... \
	./internal/deploy/... ./internal/backup/... ./internal/routing/... ./internal/secret/...
# Modules may import only kernel and the stdlib (hexagonal rule).
FORBIDDEN := internal/adapters|spf13/cobra|moby/moby|docker/docker|go-sql-driver|jackc/pgx|filippo.io/age|minio-go|azure-sdk-for-go|aws-sdk-go|k8s.io
# Modules other than kernel do not touch the host: files, processes and the
# network are behind ports (adapters/localfs, swarm, sqldb...).
HOST_FREE := ./internal/codebase/... ./internal/site/... ./internal/deploy/... \
	./internal/backup/... ./internal/routing/... ./internal/secret/...
HOST_PKGS := os|os/exec|path/filepath|syscall|net|net/http

# Analysis tools, pinned; `go run` fetches them, nothing to install.
GOLANGCI  := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
GOVULN    := go run golang.org/x/vuln/cmd/govulncheck@v1.11.0

# Coverage gate: these packages must stay at 100% of statements.
COVER_PKGS := ./cmd/...,./internal/...,./stack/...
COVER_MIN  := 100.0

# Throwaway databases for the sqldb tests (make testdb-up / testdb-down).
TESTDB_MARIADB  := colony-test-mariadb
TESTDB_POSTGRES := colony-test-postgres
TESTDB_S3       := colony-test-s3
TESTDB_AZURE    := colony-test-azure
export COLONY_TEST_MARIADB_DSN  ?= root:test@tcp(127.0.0.1:13306)/?multiStatements=true&parseTime=true
export COLONY_TEST_POSTGRES_DSN ?= host=127.0.0.1 port=15432 user=postgres password=test sslmode=disable
# The same databases for the drop-in's PHPUnit tests.
export COLONY_TEST_DB_HOST       ?= 127.0.0.1
export COLONY_TEST_MARIADB_PORT  ?= 13306
export COLONY_TEST_POSTGRES_PORT ?= 15432
# An S3-compatible server (versitygw) for the s3store tests.
export COLONY_TEST_S3_ENDPOINT   ?= http://127.0.0.1:19000
export COLONY_TEST_S3_KEY        ?= colonytest
export COLONY_TEST_S3_SECRET     ?= colonytestsecret
# Azurite (Azure Blob emulator) for the azstore tests.
export COLONY_TEST_AZURE_ENDPOINT ?= http://127.0.0.1:10000/devstoreaccount1
# Docker Desktop shows them in the "colony" group.
TESTDB_LABEL := --label com.docker.compose.project=colony

# The drop-ins' PHP tools (runtimes/<runtime>/composer.json, dev only).
RUNTIMES  := drupal wordpress
COMPOSER  := composer --no-interaction --no-progress --quiet
PHP_IMAGE := colony-php-test
# Runs $(1) in each runtimes/<runtime>, stopping at the first failure.
each_runtime = @set -e; for r in $(RUNTIMES); do echo "==> runtimes/$$r"; (cd runtimes/$$r && $(1)); done

# The .NET runtime's library (runtimes/dotnet): analyzers (latest-all,
# warnings are errors) at build, dotnet format, tests with line and branch
# coverage. DOTNET_IMAGE runs it without a local .NET SDK.
DOTNET_DIR   := runtimes/dotnet
DOTNET_IMAGE := $(call image,dotnet-sdk)
DOTNET_COVER := TestResults/coverage.xml

.DEFAULT_GOAL := build
.PHONY: help build linux image helm markdown editorconfig sql dockerfile shellcheck workflows vet lint vuln deps php-vendor php php-test php-cover php-cover-docker dotnet dotnet-cover dotnet-lock dotnet-docker test cover testdb-up testdb-down check update clean

help: ## this list
	@awk -F':.*## ' '/^[a-z][a-z-]*:.*## / { printf "  %-18s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## the colony binary for this machine, in bin/
	go build -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/colony

linux: ## static Linux binary for the Swarm manager (ARCH=amd64|arm64)
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN)-linux-$(ARCH) ./cmd/colony

vet: ## go vet
	go vet ./...

lint: ## golangci-lint: staticcheck, gosec, errcheck, revive, gocritic... (.golangci.yml)
	$(GOLANGCI) run ./...

vuln: ## known vulnerabilities in reachable code
	$(GOVULN) ./...

deps: ## the hexagonal rule: modules import only kernel and the stdlib, and touch no host
	@go list -deps $(MODULES) > .deps.txt
	@! grep -E '$(FORBIDDEN)' .deps.txt || { rm -f .deps.txt; echo 'modules must not import adapters, cobra, Docker or database drivers' >&2; exit 1; }
	@rm -f .deps.txt
	@! go list -f '{{.ImportPath}}:{{range .Imports}} {{.}}{{end}}' $(HOST_FREE) | grep -E ' ($(HOST_PKGS))( |$$)' \
		|| { echo 'modules must reach files, processes and the network through ports' >&2; exit 1; }

php-vendor: ## the drop-ins' Composer dev tools (composer.lock)
	$(call each_runtime,[ vendor -nt composer.lock ] || { $(COMPOSER) install && touch vendor; })

markdown: ## markdownlint on every Markdown file (.markdownlint-cli2.yaml)
	docker run --rm -v "$(CURDIR)":/w -w /w $(call image,markdownlint)

editorconfig: ## every file against .editorconfig: indentation, final newline, trailing spaces
	docker run --rm -v "$(CURDIR)":/check -w /check $(call image,editorconfig-checker) editorconfig-checker

sql: ## sqlfluff on the migrations, each in its engine's dialect
	docker run --rm -v "$(CURDIR)/internal/adapters/sqldb/migrations":/sql -w /sql $(call image,sqlfluff) lint .

dockerfile: ## hadolint on the Dockerfiles
	for f in Dockerfile runtimes/drupal/tests/Dockerfile; do docker run --rm -i $(call image,hadolint) < $$f || exit 1; done

shellcheck: ## shellcheck on the sh -c scripts colony runs in containers (TestShellScripts)
	rm -rf .shellcheck && mkdir .shellcheck
	COLONY_SHELL_DIR="$(CURDIR)/.shellcheck" go test -count=1 -run '^TestShellScripts$$' ./internal/adapters/dbdump/
	docker run --rm -v "$(CURDIR)/.shellcheck":/s -w /s $(call image,shellcheck) -s sh $$(cd .shellcheck && ls)

workflows: ## actionlint on the GitHub workflows, with shellcheck on their run: scripts
	docker run --rm -v "$(CURDIR)":/repo -w /repo $(call image,actionlint)

helm: ## Helm chart lint (strict) and render
	docker run --rm -v "$(CURDIR)/$(CHART)":/chart $(call image,helm) lint --strict /chart -f /chart/ci/lint-values.yaml
	docker run --rm -v "$(CURDIR)/$(CHART)":/chart $(call image,helm) template colony /chart -f /chart/ci/lint-values.yaml >/dev/null

image: ## the colony CLI image for Kubernetes (deploy/helm/colony)
	docker build --build-arg VERSION=$(VERSION) -t colony:$(VERSION) .

php: php-vendor ## PHP lint, coding standard (phpcs, Drupal) and PHPStan (level max, strict rules) on the drop-ins and their tests
	$(call each_runtime,php -l colony*.php && vendor/bin/phpcs && vendor/bin/phpstan analyse --no-progress)

php-test: php-vendor ## PHPUnit (registry tests need make testdb-up; APCu tests need apc.enable_cli)
	$(call each_runtime,vendor/bin/phpunit)

php-cover: php-vendor ## PHPUnit + 100% coverage gate on the drop-ins (needs pcov, APCu, make testdb-up)
	$(call each_runtime,vendor/bin/phpunit --coverage-clover coverage.xml && php tests/coverage-check.php coverage.xml $(COVER_MIN))

php-cover-docker: php-vendor ## php-cover in a PHP image with pcov and APCu
	docker build -q -t $(PHP_IMAGE) -f runtimes/drupal/tests/Dockerfile runtimes/drupal/tests >/dev/null
	docker run --rm -v "$(CURDIR)":/src -w /src -e COLONY_TEST_DB_HOST=host.docker.internal \
		-e COLONY_TEST_MARIADB_PORT -e COLONY_TEST_POSTGRES_PORT $(PHP_IMAGE) \
		sh -c 'set -e; for r in $(RUNTIMES); do cd /src/runtimes/$$r; vendor/bin/phpunit --coverage-clover coverage.xml; php tests/coverage-check.php coverage.xml $(COVER_MIN); done'

dotnet: ## .NET build with every analyzer as an error, dotnet format and CSharpier (.config/dotnet-tools.json)
	cd $(DOTNET_DIR) && dotnet build Colony.slnx -nologo -v q && dotnet format Colony.slnx --verify-no-changes -v q \
		&& dotnet tool restore >/dev/null && dotnet csharpier check .

dotnet-cover: ## .NET tests + 100% line and branch coverage gate (registry tests need make testdb-up)
	cd $(DOTNET_DIR) && rm -f -r TestResults && dotnet test --solution Colony.slnx -v q -- --coverage --coverage-output-format cobertura \
		--coverage-output coverage.xml --coverage-settings "$(CURDIR)/$(DOTNET_DIR)/coverage.runsettings"
	@grep -q '<coverage line-rate="1" branch-rate="1"' $(DOTNET_DIR)/$(DOTNET_COVER) \
		|| { grep -m1 -o '<coverage [^>]*' $(DOTNET_DIR)/$(DOTNET_COVER) >&2; echo '.NET coverage is below 100%' >&2; exit 1; }

dotnet-lock: ## rewrite the NuGet lock files after a package version change
	cd $(DOTNET_DIR) && dotnet restore Colony.slnx --force-evaluate -v q

dotnet-docker: ## make dotnet dotnet-cover in $(DOTNET_IMAGE)
	docker run --rm -v "$(CURDIR)":/src -v colony-nuget:/root/.nuget -w /src -e COLONY_TEST_DB_HOST=host.docker.internal \
		-e COLONY_TEST_MARIADB_PORT -e COLONY_TEST_POSTGRES_PORT $(DOTNET_IMAGE) \
		sh -c 'apt-get update -qq >/dev/null && apt-get install -qq -y make >/dev/null && make dotnet dotnet-cover'

test: ## unit tests with the race detector (sqldb tests need make testdb-up)
	go test -race ./...

cover: ## tests + coverage gate on COVER_PKGS (needs make testdb-up)
	go test -race -covermode=atomic -coverpkg=$(COVER_PKGS) -coverprofile=coverage.out ./...
	@go tool cover -func=coverage.out | awk '/^total:/ { sub("%","",$$3); print "coverage: " $$3 "% (gate $(COVER_MIN)%)"; if ($$3+0 < $(COVER_MIN)) { exit 1 } }' \
		|| { go tool cover -func=coverage.out | grep -v '100.0%$$' >&2; exit 1; }

testdb-up: ## start MariaDB, PostgreSQL, S3 and Azure Blob servers for the adapter tests
	-@docker container rm --force $(TESTDB_MARIADB) $(TESTDB_POSTGRES) $(TESTDB_S3) $(TESTDB_AZURE) >/dev/null 2>&1
	docker run -d $(TESTDB_LABEL) --name $(TESTDB_AZURE) -p 127.0.0.1:10000:10000 $(call image,azurite) \
		azurite-blob --blobHost 0.0.0.0 --skipApiVersionCheck --loose
	docker run -d $(TESTDB_LABEL) --name $(TESTDB_S3) -p 127.0.0.1:19000:7070 -e ROOT_ACCESS_KEY=$(COLONY_TEST_S3_KEY) \
		-e ROOT_SECRET_KEY=$(COLONY_TEST_S3_SECRET) --entrypoint sh $(call image,versitygw) -c 'mkdir -p /tmp/vgw && exec versitygw posix /tmp/vgw'
	docker run -d $(TESTDB_LABEL) --name $(TESTDB_MARIADB) -e MARIADB_ROOT_PASSWORD=test -p 127.0.0.1:13306:3306 $(call image,mariadb)
	docker run -d $(TESTDB_LABEL) --name $(TESTDB_POSTGRES) -e POSTGRES_PASSWORD=test -p 127.0.0.1:15432:5432 $(call image,postgres)
	@for i in $$(seq 1 60); do \
		docker exec $(TESTDB_MARIADB) healthcheck.sh --connect --innodb_initialized >/dev/null 2>&1 && \
		docker exec $(TESTDB_POSTGRES) pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1 && exit 0; sleep 2; \
	done; echo 'test databases did not start' >&2; exit 1

testdb-down: ## stop and remove the make testdb-up containers
	docker container rm --force $(TESTDB_MARIADB) $(TESTDB_POSTGRES) $(TESTDB_S3) $(TESTDB_AZURE)

check: vet lint vuln build deps helm image markdown editorconfig sql dockerfile shellcheck workflows php cover php-test dotnet-docker ## every gate CI runs, in one go

update: ## latest versions of every Go dependency
	go get -u ./...
	go mod tidy

clean: ## remove build and test output
	rm -f -r bin $(DOTNET_DIR)/TestResults $(DOTNET_DIR)/*/*/bin $(DOTNET_DIR)/*/*/obj
	rm -f coverage.out runtimes/*/coverage.xml
	rm -f -r runtimes/*/.phpunit.cache .shellcheck
