[Setup]
AppId=app.silencecut.desktop
AppName=SilenceCut
AppVersion={#AppVersion}
ChangesAssociations=yes
DefaultDirName={autopf}\SilenceCut
PrivilegesRequired=lowest
ArchitecturesAllowed=x64os
ArchitecturesInstallIn64BitMode=x64os
MinVersion=10.0
DisableProgramGroupPage=yes
UninstallDisplayIcon={app}\SilenceCut.exe
SetupIconFile={#IconFile}
OutputDir={#OutputDir}
OutputBaseFilename=SilenceCut-windows-x64-setup
Compression=lzma2
SolidCompression=yes

[Files]
Source: "{#BundleDir}\*"; DestDir: "{app}"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{autoprograms}\SilenceCut"; Filename: "{app}\SilenceCut.exe"

[Registry]
Root: HKCU; Subkey: "Software\Classes\.silencecut"; ValueType: string; ValueData: "SilenceCut.Project"; Flags: createvalueifdoesntexist
Root: HKCU; Subkey: "Software\Classes\.silencecut\OpenWithProgids"; ValueType: string; ValueName: "SilenceCut.Project"; ValueData: ""; Flags: uninsdeletevalue uninsdeletekeyifempty
Root: HKCU; Subkey: "Software\Classes\SilenceCut.Project"; ValueType: string; ValueData: "SilenceCut 项目"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\Classes\SilenceCut.Project\DefaultIcon"; ValueType: string; ValueData: "{app}\SilenceCut.exe,0"
Root: HKCU; Subkey: "Software\Classes\SilenceCut.Project\shell\open\command"; ValueType: string; ValueData: """{app}\SilenceCut.exe"" ""%1"""

[Code]
procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Handler: String;
begin
  if CurUninstallStep = usUninstall then
  begin
    if RegQueryStringValue(HKCU, 'Software\Classes\.silencecut', '', Handler) and
       (CompareText(Handler, 'SilenceCut.Project') = 0) then
      RegDeleteValue(HKCU, 'Software\Classes\.silencecut', '');
  end;
  if CurUninstallStep = usPostUninstall then
    RegDeleteKeyIfEmpty(HKCU, 'Software\Classes\.silencecut');
end;
