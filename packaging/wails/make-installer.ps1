# Builds the NSIS installer for bin/LowNotes.exe and bin/lownotes-mcp.exe (per-user install, no UAC).
# It installs a LowNotes apart, for tests. With -Release it takes the place of v0.5: only for programs built with
# local.Published ("wails3 task release").
# makensis comes from PATH or from the NSIS copy Tauri caches in %LOCALAPPDATA%\tauri\NSIS.
param([switch]$Release, [string]$Binary = "$PSScriptRoot\..\..\bin\LowNotes.exe", [string]$Bridge = "$PSScriptRoot\..\..\bin\lownotes-mcp.exe")
$makensis = (Get-Command makensis -ErrorAction SilentlyContinue).Source
if (-not $makensis) {
  $makensis = Get-ChildItem "$env:LOCALAPPDATA\tauri\NSIS" -Recurse -Filter makensis.exe -ErrorAction SilentlyContinue |
    Select-Object -First 1 -ExpandProperty FullName
}
if (-not $makensis) { Write-Error 'makensis not found (install NSIS or run a Tauri bundle once)'; exit 1 }
$version = (Get-Content "$PSScriptRoot\..\..\package.json" -Raw | ConvertFrom-Json).version
$more = @("-DINFO_PRODUCTVERSION=$version")
if ($Release) { $more += '-DLOWNOTES_RELEASE' }
& $makensis @more -DWAILS_INSTALL_SCOPE=user -DREQUEST_EXECUTION_LEVEL=user "-DARG_WAILS_AMD64_BINARY=$((Resolve-Path $Binary).Path)" "-DARG_MCP_BRIDGE_BINARY=$((Resolve-Path $Bridge).Path)" "$PSScriptRoot\nsis\project.nsi"
exit $LASTEXITCODE
