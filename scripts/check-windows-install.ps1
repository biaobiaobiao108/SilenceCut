param(
    [Parameter(Mandatory)]
    [string] $Installer
)

$ErrorActionPreference = 'Stop'
$installerPath = (Resolve-Path -LiteralPath $Installer).Path
$root = Join-Path ([IO.Path]::GetTempPath()) ("silencecut-install-" + [guid]::NewGuid().ToString('N'))
$installPath = Join-Path $root 'app'
$log = Join-Path $root 'setup.log'
$uninstallKey = 'Software\Microsoft\Windows\CurrentVersion\Uninstall\app.silencecut.desktop_is1'
$extensionKey = 'HKCU:\Software\Classes\.silencecut'
$projectKey = 'HKCU:\Software\Classes\SilenceCut.Project'
foreach ($hive in @('HKCU:', 'HKLM:')) {
    if (Test-Path (Join-Path $hive $uninstallKey)) {
        throw 'Use a Windows account or runner without an existing SilenceCut installation.'
    }
}
if ((Test-Path $extensionKey) -or (Test-Path $projectKey)) {
    throw 'Use a Windows account or runner without an existing .silencecut file association.'
}

New-Item -ItemType Directory -Path $root | Out-Null
$setup = Start-Process -FilePath $installerPath -ArgumentList @(
    '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', "/DIR=`"$installPath`"", "/LOG=`"$log`""
) -WindowStyle Hidden -Wait -PassThru
if ($setup.ExitCode -ne 0) {
    Get-Content -LiteralPath $log -ErrorAction SilentlyContinue
    throw "Installer returned $($setup.ExitCode)"
}

$app = $null
$uninstaller = Join-Path $installPath 'unins000.exe'
try {
    foreach ($file in @('SilenceCut.exe', 'Notices\SilenceCut.txt', 'Notices\Go\LICENSE', 'Notices\FFmpeg\LICENSE.md')) {
        if (!(Test-Path -LiteralPath (Join-Path $installPath $file) -PathType Leaf)) {
            throw "Installed file missing: $file"
        }
    }
    if ((Get-Item $extensionKey).GetValue('') -ne 'SilenceCut.Project' -or
        'SilenceCut.Project' -notin (Get-Item "$extensionKey\OpenWithProgids").GetValueNames()) {
        throw 'Installed .silencecut file association is missing.'
    }
    $openCommand = (Get-Item "$projectKey\shell\open\command").GetValue('')
    if ($openCommand -cne ('"{0}\SilenceCut.exe" "%1"' -f $installPath)) {
        throw "Unexpected project open command: $openCommand"
    }
    $previousPath = $env:PATH
    try {
        $env:PATH = "$env:SystemRoot\System32;$env:SystemRoot"
        $app = Start-Process -FilePath (Join-Path $installPath 'SilenceCut.exe') -WorkingDirectory $root -WindowStyle Hidden -PassThru
    } finally {
        $env:PATH = $previousPath
    }
    if ($app.WaitForExit(5000)) {
        throw "Installed application exited during startup: $($app.ExitCode)"
    }
} finally {
    if ($app -and !$app.HasExited) {
        if (!$app.CloseMainWindow() -or !$app.WaitForExit(5000)) {
            Stop-Process -Id $app.Id -ErrorAction SilentlyContinue
            $app.WaitForExit()
        }
    }
    if (Test-Path -LiteralPath $uninstaller) {
        $remove = Start-Process -FilePath $uninstaller -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART' -WindowStyle Hidden -Wait -PassThru
        if ($remove.ExitCode -ne 0) {
            throw "Uninstaller returned $($remove.ExitCode)"
        }
    }
}
if (Test-Path -LiteralPath (Join-Path $installPath 'SilenceCut.exe')) {
    throw 'Uninstaller left the app executable installed.'
}
if ((Test-Path $extensionKey) -or (Test-Path $projectKey)) {
    throw 'Uninstaller left project file association entries installed.'
}
Write-Output 'Windows installation, file association, isolated launch and uninstallation passed.'
