<#
.SYNOPSIS
    Rebuild libbox-full.aar for the Full distribution of ResultV Android.

.DESCRIPTION
    Invokes `gomobile bind` with the correct tags and output path.
    Run from the repo root or any subdirectory — the script resolves
    paths relative to its own location.

.PARAMETER WithNaive
    Include the `with_naive_outbound` build tag. Requires NDK 28+.

.EXAMPLE
    .\scripts\build-android-aar.ps1
    .\scripts\build-android-aar.ps1 -WithNaive
#>
[CmdletBinding()]
param(
    [switch]$WithNaive
)

$ErrorActionPreference = 'Stop'

$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path

$Output = Join-Path $RepoRoot "android\libs\libbox-full.aar"
$OutputDir = Split-Path -Parent $Output
if (-not (Test-Path $OutputDir)) { New-Item -ItemType Directory -Path $OutputDir -Force | Out-Null }

# Base tags — shared with build-android-aar.sh so the two build paths cannot
# drift. Behaviour is tag-dependent (see internal/proxy/grpc_transport_full.go),
# so a path that drops a tag ships a binary nobody tested.
$Tags = (Get-Content (Join-Path $RepoRoot "scripts\android-build-tags.txt") -Raw).Trim()

if ($WithNaive) {
    $Tags += ",with_naive_outbound"
}

# Match build-android-aar.sh for page alignment and encrypted imports.
$LinkFlags = "-checklinkname=0 -extldflags=-Wl,-z,max-page-size=16384"
if ($env:SUBSCRIPTION_ENCRYPT_KEY) {
    $LinkFlags += " -X resultproxy-wails/internal/proxy.subscriptionEncryptKey=$env:SUBSCRIPTION_ENCRYPT_KEY"
} else {
    Write-Warning "SUBSCRIPTION_ENCRYPT_KEY is unset. Encrypted subscription imports will be unavailable."
}

Write-Host "Building AAR with tags: $Tags"
Write-Host "Output: $Output"

$PreviousGoFlags = $env:GOFLAGS
Push-Location $RepoRoot
try {
    $env:GOFLAGS = "-tags=$Tags"
    $Splat = @(
        "bind",
        "-target=android",
        "-androidapi=26",
        "-ldflags=$LinkFlags",
        "-o",
        $Output,
        "./mobile",
        "github.com/sagernet/sing-box/experimental/libbox"
    )
    & go run ./scripts/android-core-build gomobile @Splat

    if ($LASTEXITCODE -ne 0) {
        Write-Error "gomobile bind failed with exit code $LASTEXITCODE"
        exit $LASTEXITCODE
    }
} finally {
    $env:GOFLAGS = $PreviousGoFlags
    Pop-Location
}

Write-Host "✅ AAR built successfully: $Output" -ForegroundColor Green
Get-Item $Output | Select-Object Name, Length, LastWriteTime | Format-Table -AutoSize
