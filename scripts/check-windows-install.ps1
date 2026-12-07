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

    $fixture = Join-Path $root 'fixture'
    $output = Join-Path $fixture 'output'
    New-Item -ItemType Directory -Path $fixture | Out-Null
    $rate = 48000
    $samples = 2 * $rate
    $data = New-Object byte[] ($samples * 2)
    for ($i = 0; $i -lt $samples; $i++) {
        $audible = $i -lt 38400 -or $i -ge 57600
        $sample = if ($audible) {
            [int16](12000 * [Math]::Sin(2 * [Math]::PI * 440 * $i / $rate))
        } else {
            [int16]0
        }
        [BitConverter]::GetBytes($sample).CopyTo($data, $i * 2)
    }
    $wav = New-Object byte[] (44 + $data.Length)
    [Text.Encoding]::ASCII.GetBytes('RIFF').CopyTo($wav, 0)
    [BitConverter]::GetBytes([uint32](36 + $data.Length)).CopyTo($wav, 4)
    [Text.Encoding]::ASCII.GetBytes('WAVEfmt ').CopyTo($wav, 8)
    [BitConverter]::GetBytes([uint32]16).CopyTo($wav, 16)
    [BitConverter]::GetBytes([uint16]1).CopyTo($wav, 20)
    [BitConverter]::GetBytes([uint16]1).CopyTo($wav, 22)
    [BitConverter]::GetBytes([uint32]$rate).CopyTo($wav, 24)
    [BitConverter]::GetBytes([uint32]($rate * 2)).CopyTo($wav, 28)
    [BitConverter]::GetBytes([uint16]2).CopyTo($wav, 32)
    [BitConverter]::GetBytes([uint16]16).CopyTo($wav, 34)
    [Text.Encoding]::ASCII.GetBytes('data').CopyTo($wav, 36)
    [BitConverter]::GetBytes([uint32]$data.Length).CopyTo($wav, 40)
    $data.CopyTo($wav, 44)
    [IO.File]::WriteAllBytes((Join-Path $fixture 'smoke.wav'), $wav)
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'fixtures\smoke.mp4') -Destination (Join-Path $fixture 'smoke.mp4')
    $clips = @(
        @{ Start = 0; End = 800000; Keep = $true },
        @{ Start = 800000; End = 1200000; Keep = $false },
        @{ Start = 1200000; End = 2000000; Keep = $true }
    )
    $settings = @{
        Threshold = -40; Before = 0; After = 0; OnlyEnds = $false; MinPause = 0; BreathMargin = 0
    }
    $assets = @(
        @{
            path = 'smoke.wav'
            media = @{
                Duration = 2000000; Rate = 48000; Channels = 1; Video = $false
                Width = 0; Height = 0; AudioTrack = 0; AudioTrackID = 0; AudioDefault = $false
            }
            automatic_threshold = -40
            settings = $settings
            filtered = $clips
            clips = $clips
        },
        @{
            path = 'smoke.mp4'
            media = @{
                Duration = 2000000; Rate = 48000; Channels = 1; Video = $true
                Width = 160; Height = 120; AudioTrack = 1; AudioTrackID = 2; AudioDefault = $false
            }
            automatic_threshold = -40
            settings = $settings
            filtered = $clips
            clips = $clips
        }
    )
    $project = @{
        version = 2
        assets = $assets
        preset = '中等'
        level = '-40'
        before = '0.10'
        after = '0.10'
        only_ends = $false
        original_preview = $false
        selected = 0
        position = 0
        view_start = 0
        view_length = 2000000
        selection = @{ Start = 0; End = 0 }
    }
    $projectPath = Join-Path $fixture 'smoke.silencecut'
    $project | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath $projectPath -Encoding utf8
    $smoke = Start-Process -FilePath (Join-Path $installPath 'SilenceCut.exe') -ArgumentList @(
        '--install-smoke', "`"$projectPath`"", "`"$output`""
    ) -WindowStyle Hidden -Wait -PassThru
    if ($smoke.ExitCode -ne 0) {
        throw "Installed application media smoke test returned $($smoke.ExitCode)"
    }
    foreach ($name in @('smoke.wav', 'smoke.mp4')) {
        $exported = Join-Path $output $name
        if (!(Test-Path -LiteralPath $exported -PathType Leaf) -or (Get-Item -LiteralPath $exported).Length -le 44) {
            throw "Installed application did not export a readable smoke-test file: $name"
        }
    }

    $previousPath = $env:PATH
    try {
        $env:PATH = "$env:SystemRoot\System32;$env:SystemRoot"
        $app = Start-Process -FilePath (Join-Path $installPath 'SilenceCut.exe') -ArgumentList "`"$projectPath`"" `
            -WorkingDirectory $fixture -WindowStyle Hidden -PassThru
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
