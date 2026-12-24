# Builds dist\SteamLookup.exe. Needs Go 1.26 or newer (https://go.dev/dl/), nothing else.
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot
go test ./internal/...
if ($LASTEXITCODE) { throw 'Tests failed' }
go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64
if ($LASTEXITCODE) { throw 'Icon step failed' }
$env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
go build -trimpath -tags 'desktop,production,wv2runtime.download' -ldflags '-s -w -H windowsgui' -o dist\SteamLookup.exe .
if ($LASTEXITCODE) { throw 'Build failed' }
Write-Host 'Built dist\SteamLookup.exe'
