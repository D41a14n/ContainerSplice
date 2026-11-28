# ctrsp-setup.ps1: install the ctrsp binary on Windows (amd64, arm64). D-100.
#
#   irm https://get.beta.containersplice.org/ctrsp-setup.ps1 | iex
#   & ([scriptblock]::Create((irm https://get.beta.containersplice.org/ctrsp-setup.ps1))) -Version v0.1.0 -Dir C:\tools
#   & ([scriptblock]::Create((irm https://get.beta.containersplice.org/ctrsp-setup.ps1))) -Uninstall
#
# Downloads ctrsp.exe and SHA256SUMS over HTTPS from the same host, checks the SHA-256, installs to
# "$env:ProgramFiles\ctrsp" when run as administrator, else "$env:LOCALAPPDATA\Programs\ctrsp", and adds that folder to
# the machine or user PATH (-NoPath skips this). -Uninstall removes ctrsp.exe and the PATH entry. Works in Windows PowerShell 5.1 and PowerShell 7.
# Environment: CTRSP_VERSION, CTRSP_INSTALL_DIR, CTRSP_NO_PATH=1; for tests only CTRSP_BASE_URL and CTRSP_PATH_KEY (an
# HKCU subkey whose Path value is edited instead of the real user PATH).
#
# Errors are thrown, never `exit`, so a failure under `iex` does not close the user's shell. Everything is inside one
# function, called on the last line, so a download cut off half-way runs nothing.

function Install-Ctrsp {
  [CmdletBinding()]
  param(
    [string]$Version = $env:CTRSP_VERSION,
    [string]$Dir = $env:CTRSP_INSTALL_DIR,
    [switch]$NoPath = ($env:CTRSP_NO_PATH -eq '1'),
    [switch]$Uninstall,
    [switch]$Help
  )
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue'   # the progress bar makes Invoke-WebRequest many times slower on 5.1
  function Fail([string]$msg) { throw "ctrsp-setup: error: $msg" }
  function Say([string]$msg) { Write-Host "ctrsp-setup: $msg" }

  if ($Help) {
    Write-Host 'usage: ctrsp-setup.ps1 [-Version vX.Y.Z] [-Dir DIR] [-NoPath] [-Uninstall]   (env: CTRSP_VERSION, CTRSP_INSTALL_DIR, CTRSP_NO_PATH=1)'
    return
  }

  $base = if ($env:CTRSP_BASE_URL) { $env:CTRSP_BASE_URL.TrimEnd('/') } else { 'https://get.beta.containersplice.org' }
  # https only; plain http only for a local test server.
  if ($base -notmatch '^https://' -and $base -notmatch '^http://(127\.0\.0\.1|localhost):[0-9]+(/[^?#]*)?$') {
    Fail 'CTRSP_BASE_URL must be https'
  }

  $onWindows = ($PSVersionTable.PSEdition -eq 'Desktop') -or $IsWindows
  if (-not $onWindows) { Fail 'this script is for Windows; on Linux use: curl -fsSL https://get.beta.containersplice.org/ctrsp-setup | sh' }

  $admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole(
    [Security.Principal.WindowsBuiltInRole]::Administrator)
  $machineDir = Join-Path $env:ProgramFiles 'ctrsp'
  $dirGiven = [bool]$Dir
  if (-not $Dir) {
    $Dir = if ($admin) { $machineDir } else { Join-Path $env:LOCALAPPDATA 'Programs\ctrsp' }
  }
  # One spelling for every comparison: relative to the PowerShell location, '/' turned into '\', no trailing '\'.
  $Dir = [IO.Path]::GetFullPath($ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Dir)).TrimEnd('\')
  if ($Dir -match '^[A-Za-z]:$') { $Dir += '\' }   # keep a drive root as C:\ (bare C: means "current folder on C:")
  # Machine PATH for an administrator install under Program Files, else the user PATH.
  $pf = $env:ProgramFiles.TrimEnd('\') + '\'
  $scope = if ($admin -and ($Dir + '\').StartsWith($pf, [StringComparison]::OrdinalIgnoreCase)) { 'Machine' } else { 'User' }

  # Edit the registry value directly so entries like %USERPROFILE%\bin stay unexpanded (REG_EXPAND_SZ).
  # $add: append $d if missing; else remove every entry equal to $d. Returns $true when the value changed.
  function Edit-Path([string]$d, [bool]$add) {
    $testKey = $env:CTRSP_PATH_KEY
    $key = if ($testKey) {
      [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey($testKey)
    } elseif ($scope -eq 'Machine') {
      [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey('SYSTEM\CurrentControlSet\Control\Session Manager\Environment', $true)
    } else {
      [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    }
    try {
      $cur = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
      $parts = @($cur -split ';' | Where-Object { $_ -ne '' })
      $same = { param($e) [Environment]::ExpandEnvironmentVariables($e).TrimEnd('\') -ieq $d.TrimEnd('\') }
      $present = @($parts | Where-Object { & $same $_ }).Count -gt 0
      if ($add -and -not $present) { $parts = $parts + $d }
      elseif (-not $add -and $present) { $parts = @($parts | Where-Object { -not (& $same $_) }) }
      else { return $false }
      $key.SetValue('Path', ($parts -join ';'), [Microsoft.Win32.RegistryValueKind]::ExpandString)
    } finally { $key.Close() }
    if (-not $testKey) {
      # Setting any variable through .NET broadcasts WM_SETTINGCHANGE, so new shells see the new PATH.
      [Environment]::SetEnvironmentVariable('CTRSP_SETUP_TMP', '1', $scope)
      [Environment]::SetEnvironmentVariable('CTRSP_SETUP_TMP', $null, $scope)
    }
    return $true
  }

  if ($Uninstall) {
    # An administrator install is not visible from a normal shell's default folder: say so instead of "uninstalled".
    if (-not $dirGiven -and -not $admin -and -not (Test-Path -LiteralPath (Join-Path $Dir 'ctrsp.exe')) -and
        (Test-Path -LiteralPath (Join-Path $machineDir 'ctrsp.exe'))) {
      Fail "ctrsp is installed in $machineDir; run the uninstall as administrator"
    }
    foreach ($n in 'ctrsp.exe', '.ctrsp.new.exe', '.ctrsp.old.exe') {
      $f = Join-Path $Dir $n
      if (Test-Path -LiteralPath $f) {
        try { Remove-Item -LiteralPath $f -Force } catch { Fail "cannot remove $f (is ctrsp running?): $($_.Exception.Message)" }
      }
    }
    # Remove the folder if it is now empty, but never a drive root.
    if ([IO.Path]::GetPathRoot($Dir) -ne $Dir -and (Test-Path -LiteralPath $Dir) -and -not (Get-ChildItem -LiteralPath $Dir -Force)) {
      Remove-Item -LiteralPath $Dir -Force
    }
    if (Edit-Path $Dir $false) { Say "removed $Dir from the $($scope.ToLower()) PATH" }
    Say "uninstalled ctrsp from $Dir"
    return
  }

  # The real CPU, also from a 32-bit or emulated PowerShell (PROCESSOR_ARCHITEW6432 is set under WOW64).
  $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
  try {
    $os = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
    if ($os) { $cpu = $os }
  } catch { }  # older .NET Framework: keep the environment value
  switch -regex ($cpu) {
    '^(AMD64|X64)$' { $arch = 'amd64' }
    '^ARM64$'       { $arch = 'arm64' }
    default         { Fail "unsupported CPU $cpu`: only amd64 and arm64" }
  }

  # Windows PowerShell 5.1 may default to TLS 1.0; ask for 1.2 (and 1.3 where .NET knows it).
  if ($PSVersionTable.PSEdition -eq 'Desktop') {
    $p = [Net.SecurityProtocolType]::Tls12
    try { $p = $p -bor [Net.SecurityProtocolType]'Tls13' } catch { }
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor $p
  }
  function Get-File([string]$url, [string]$out) {
    try {
      Invoke-WebRequest -Uri $url -OutFile $out -UseBasicParsing -MaximumRedirection 0 -ErrorAction Stop
    } catch {
      Fail "download failed: $url ($($_.Exception.Message))"
    }
  }

  $tmp = Join-Path ([IO.Path]::GetTempPath()) ("ctrsp-setup-" + [Guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory -Path $tmp | Out-Null
  try {
    if (-not $Version) {
      Get-File "$base/ctrsp/latest" (Join-Path $tmp 'latest')
      $Version = (Get-Content -Raw (Join-Path $tmp 'latest')).Trim()
    }
    if ($Version -notmatch '^v[0-9][A-Za-z0-9.+-]*$') { Fail "bad version '$Version' (expected vX.Y.Z)" }

    $file = "ctrsp-windows-$arch.exe"
    $url = "$base/ctrsp/$Version"
    Say "downloading ctrsp $Version for windows/$arch"
    $exe = Join-Path $tmp $file
    $sums = Join-Path $tmp 'SHA256SUMS'
    Get-File "$url/$file" $exe
    Get-File "$url/SHA256SUMS" $sums

    $want = $null
    foreach ($line in Get-Content $sums) {
      $f = $line -split '\s+', 2
      if ($f.Count -eq 2 -and ($f[1] -eq $file -or $f[1] -eq "*$file")) { $want = $f[0].ToLowerInvariant() }
    }
    if (-not $want) { Fail "$file is not listed in SHA256SUMS" }
    $got = (Get-FileHash -Algorithm SHA256 -LiteralPath $exe).Hash.ToLowerInvariant()
    if ($got -ne $want) { Fail "SHA-256 mismatch for $file`: got $got, want $want" }
    Say "SHA-256 ok ($got)"

    if (-not (Test-Path -LiteralPath $Dir)) { New-Item -ItemType Directory -Force -Path $Dir | Out-Null }
    $Dir = (Resolve-Path -LiteralPath $Dir).ProviderPath
    $target = Join-Path $Dir 'ctrsp.exe'

    # A running ctrsp.exe cannot be overwritten, but it can be renamed: copy next to the target, move the old one
    # aside, rename the new one in. The old copy is removed now if possible, else on the next run.
    $new = Join-Path $Dir '.ctrsp.new.exe'
    $old = Join-Path $Dir '.ctrsp.old.exe'
    Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
    Copy-Item -LiteralPath $exe -Destination $new -Force
    if (Test-Path -LiteralPath $target) { Move-Item -LiteralPath $target -Destination $old -Force }
    Move-Item -LiteralPath $new -Destination $target -Force
    Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
    Say "installed $target"
    try { & $target version } catch { }

    $onPath = ($env:Path -split ';' | ForEach-Object { $_.TrimEnd('\') }) -contains $Dir.TrimEnd('\')
    if ($NoPath) {
      if (-not $onPath) { Say "note: $Dir is not on PATH" }
    } else {
      if (Edit-Path $Dir $true) { Say "added $Dir to the $($scope.ToLower()) PATH (new terminals will see it)" }
      if (-not $onPath) { $env:Path = "$env:Path;$Dir" }
    }
  } finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
  }
}

Install-Ctrsp @args
