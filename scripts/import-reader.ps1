# Offline transfer of this project's dedicated Web K profile into an empty Compose volume.
# Neither the bot credentials nor browser storage are written to the build context.
param(
    [ValidateSet('msedge','chrome')][string]$Browser = 'msedge',
    [string]$DataDirectory = 'data',
    [switch]$IncludeJournal
)
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
Push-Location -LiteralPath $root
try {
    $source = (Resolve-Path -LiteralPath $DataDirectory).Path
    $profile = Join-Path $source "reader\telegram-web-profile\$Browser\Default"
    if (!(Test-Path -LiteralPath (Join-Path $profile 'Local Storage') -PathType Container)) {
        throw 'Missing dedicated Telegram Web profile'
    }
    if (Get-Process -Name 'mcp-telegram*' -ErrorAction SilentlyContinue) {
        throw 'Stop the native mcp-telegram server before transferring its profile'
    }
    $browsers = Get-CimInstance Win32_Process -Filter "Name='msedge.exe' OR Name='chrome.exe'"
    $profileRoot = [regex]::Escape((Split-Path -Parent $profile))
    if ($browsers | Where-Object { $_.CommandLine -match $profileRoot }) {
        throw 'Close the dedicated browser before transferring its profile'
    }
    $running = docker compose ps --status running --quiet bridge
    if ($LASTEXITCODE -ne 0 -or $running) { throw 'Stop the Compose service before import' }
    $container = docker compose ps --all --quiet bridge
    if ($LASTEXITCODE -ne 0 -or !$container) { throw 'Run docker compose create bridge first' }
    $mounts = docker inspect --format '{{json .Mounts}}' $container | ConvertFrom-Json
    if ($LASTEXITCODE -ne 0) { throw 'Cannot inspect the target volumes' }
    $reader = ($mounts | Where-Object { $_.Destination -eq '/data/reader' -and $_.Type -eq 'volume' }).Name
    $journal = ($mounts | Where-Object { $_.Destination -eq '/data' -and $_.Type -eq 'volume' }).Name
    if (!$reader -or !$journal -or $reader -eq $journal) { throw 'Expected separate named volumes' }
    $image = docker inspect --format '{{.Image}}' $container
    if ($LASTEXITCODE -ne 0 -or !$image) { throw 'Image missing' }
    $mode = if ($IncludeJournal) { 'both' } else { 'reader' }
    $copy = @'
set -eu
umask 077
profile=/source/reader/telegram-web-profile/$1/Default
dest=/session/telegram-web-profile
test -d "$profile/Local Storage"
test ! -e "$dest/chromium" || { echo "Target browser profile already exists"; exit 1; }
if [ "$2" = both ]; then
    test -s /source/publications.sqlite3
    for suffix in '' -wal -shm -journal; do
        test ! -e "/journal/publications.sqlite3$suffix" || { echo "Target journal already exists"; exit 1; }
    done
    test -w /journal
fi
mkdir -p "$dest"
temp=$(mktemp -d "$dest/.import-XXXXXXXX")
mkdir "$temp/Default"
for name in 'Local Storage' IndexedDB 'Session Storage' 'File System' 'WebStorage'; do
    if [ -d "$profile/$name" ]; then
        cp -R "$profile/$name" "$temp/Default/"
    fi
done
if [ "$2" = both ]; then
    for suffix in -wal -journal ''; do
        file=publications.sqlite3$suffix
        if [ -s "/source/$file" ]; then
            cp "/source/$file" "/journal/$file"
            cmp "/source/$file" "/journal/$file"
        fi
    done
fi
mv "$temp" "$dest/chromium"
echo "Dedicated Chromium profile imported. Source unchanged."
'@
    $copy.Replace("`r","") | docker run --rm -i --network none --read-only --cap-drop=ALL --security-opt=no-new-privileges:true `
        --mount "type=bind,source=$source,target=/source,readonly" `
        --mount "type=volume,source=$reader,target=/session" `
        --mount "type=volume,source=$journal,target=/journal" `
        --entrypoint /bin/sh $image -s -- $Browser $mode
    if ($LASTEXITCODE -ne 0) { throw 'Import failed. Check volume permissions and occupancy.' }
} finally {
    Pop-Location
}
