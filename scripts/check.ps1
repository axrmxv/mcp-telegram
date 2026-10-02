# Run Go tooling in Docker when Go is not installed on Windows.
$ErrorActionPreference = 'Stop'
$projectPath = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$dockerArgs = @('run', '--rm', '--mount', "type=bind,source=$projectPath,target=/workspace", '--workdir', '/workspace', '-e', 'GOMODCACHE=/workspace/.local/go-mod', '-e', 'GOCACHE=/workspace/.local/go-build', 'golang:1.26.8')
$unformatted = & docker @dockerArgs gofmt -l cmd internal
if ($LASTEXITCODE -ne 0) { throw 'gofmt failed' }
if ($unformatted) { throw "Run gofmt -w cmd internal. Unformatted files: $unformatted" }
& docker @dockerArgs go mod verify
if ($LASTEXITCODE -ne 0) { throw 'go mod verify failed' }
& docker @dockerArgs go vet ./...
if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }
& docker @dockerArgs go test -race -count=1 -timeout=2m ./...
if ($LASTEXITCODE -ne 0) { throw 'go test failed' }
