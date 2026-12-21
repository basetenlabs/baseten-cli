# CI only: run by .github/workflows/publish.yml, not by people (see README.md).
#
# Checks that both Windows archives for $env:VERSION are in dist and that each
# baseten.exe is signed by Baseten Labs, Inc. and timestamped.
#
# Env: VERSION

if ($env:GITHUB_ACTIONS -ne 'true') {
  Write-Error "verify-windows-signatures.ps1 runs only in GitHub Actions (see .github/scripts/README.md)."
  exit 1
}
$ErrorActionPreference = 'Stop'
$expected = (@('amd64', 'arm64') | ForEach-Object { "baseten_$($env:VERSION)_windows_$_.zip" }) -join ', '
$zips = @(Get-ChildItem dist -Filter *.zip | Sort-Object Name)
$found = ($zips | ForEach-Object Name) -join ', '
if ($found -ne $expected) { throw "expected $expected, found $found" }
$failed = $false
foreach ($zip in $zips) {
  $dir = Join-Path dist $zip.BaseName
  Expand-Archive $zip.FullName -DestinationPath $dir
  $sig = Get-AuthenticodeSignature (Join-Path $dir baseten.exe)
  Write-Host "$($zip.Name): $($sig.Status) / $($sig.SignerCertificate.Subject) / timestamped: $($null -ne $sig.TimeStamperCertificate)"
  if ($sig.Status -ne 'Valid' -or
      $sig.SignerCertificate.Subject -notlike '*O="Baseten Labs, Inc."*' -or
      $null -eq $sig.TimeStamperCertificate) {
    Write-Host "::error::$($zip.Name) is not signed and timestamped by Baseten Labs, Inc."
    $failed = $true
  }
}
if ($failed) { exit 1 }
