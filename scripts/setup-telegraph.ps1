# Run from PowerShell 7. The account token is written only to the chosen .env file.
[CmdletBinding(SupportsShouldProcess)]
param(
    [string]$EnvFile = (Join-Path $PSScriptRoot '../.env'),
    [ValidateLength(1, 32)][string]$AccountName = 'MCP Telegram'
)
$ErrorActionPreference = 'Stop'
$target = (Resolve-Path -LiteralPath $EnvFile).Path
if (-not $PSCmdlet.ShouldProcess($target, 'Create a Telegraph account and save its access token')) { return }
$stream = [IO.File]::Open($target, 'Open', 'ReadWrite', 'None')
try {
    $encoding = [Text.UTF8Encoding]::new($false, $true)
    $reader = [IO.StreamReader]::new($stream, $encoding, $true, 1024, $true)
    try { $original = $reader.ReadToEnd() } finally { $reader.Dispose() }
    $entry = [regex]'(?m)^[ \t]*(?:export[ \t]+)?TELEGRAPH_ACCESS_TOKEN[ \t]*=[ \t]*([^\r\n]*)'
    $entries = $entry.Matches($original)
    if ($entries.Count -gt 1) { throw 'Multiple TELEGRAPH_ACCESS_TOKEN entries. Keep one entry and retry.' }
    if ($entries.Count -eq 1 -and $entries[0].Groups[1].Value.Trim() -notin @('', '""', "''")) {
        Write-Output 'TELEGRAPH_ACCESS_TOKEN is already configured.'
        return
    }
    $account = Invoke-RestMethod -Method Post -Uri 'https://api.telegra.ph/createAccount' -TimeoutSec 30 -MaximumRedirection 0 -Body @{
        short_name = $AccountName
        author_name = $AccountName
    }
    if (-not $account.ok -or [string]::IsNullOrWhiteSpace($account.result.access_token) -or $account.result.access_token -notmatch '^[A-Za-z0-9_-]+$') {
        throw 'Telegraph did not return a usable access token.'
    }
    $line = 'TELEGRAPH_ACCESS_TOKEN=' + $account.result.access_token
    if ($entries.Count -eq 1) {
        $updated = $entry.Replace($original, $line, 1)
    } else {
        $newline = if ($original.Contains("`r`n")) { "`r`n" } else { "`n" }
        $separator = if ($original.Length -gt 0 -and -not $original.EndsWith("`n")) { $newline } else { '' }
        $updated = $original + $separator + $line + $newline
    }
    $bytes = $encoding.GetBytes($updated)
    $stream.Position = 0
    $stream.Write($bytes, 0, $bytes.Length)
    $stream.SetLength($stream.Position)
    $stream.Flush($true)
    Write-Output 'TELEGRAPH_ACCESS_TOKEN saved.'
} finally {
    $stream.Dispose()
}
