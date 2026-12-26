; 1-click per-user Windows installer for Vinted Monitor (Inno Setup 6).
; Builds dist/vinted-monitor-setup.exe with zero UAC prompt and preserves
; existing config.json and hub-data.json across upgrades.

#ifndef MyAppVersion
  #define MyAppVersion "1.1.0"
#endif

[Setup]
AppId={{9B4E7C12-3D5A-4E8B-A1F0-2C6D8E4F9A10}
AppName=Vinted Monitor
AppVersion={#MyAppVersion}
AppVerName=Vinted Monitor {#MyAppVersion}
AppPublisher=Wazza0
AppPublisherURL=https://github.com/Wazza0/vinted-monitor
AppSupportURL=https://github.com/Wazza0/vinted-monitor/issues
AppUpdatesURL=https://github.com/Wazza0/vinted-monitor/releases
DefaultDirName={localappdata}\VintedMonitor
DefaultGroupName=Vinted Monitor
PrivilegesRequired=lowest
DisableWelcomePage=yes
DisableDirPage=yes
DisableProgramGroupPage=yes
DisableReadyPage=yes
DisableFinishedPage=yes
CloseApplications=yes
RestartApplications=no
SetupIconFile=..\desktop\assets\icon.ico
UninstallDisplayIcon={app}\vinted-monitor-desktop.exe
UninstallDisplayName=Vinted Monitor
OutputDir=..\dist
OutputBaseFilename=vinted-monitor-setup
Compression=lzma2/ultra64
SolidCompression=yes
WizardStyle=modern
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Files]
Source: "..\desktop\target\release\vinted-monitor-desktop.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\bin\vinted-monitor.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\config.example.json"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\config.example.json"; DestDir: "{app}"; DestName: "config.json"; Flags: onlyifdoesntexist uninsneveruninstall
Source: "..\README.md"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\LICENSE"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\extension\*"; DestDir: "{app}\extension"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{group}\Vinted Monitor"; Filename: "{app}\vinted-monitor-desktop.exe"; WorkingDir: "{app}"
Name: "{group}\Vinted Monitor (Web Hub)"; Filename: "{app}\vinted-monitor.exe"; Parameters: "-config ""{app}\config.json"""; WorkingDir: "{app}"
Name: "{group}\Uninstall Vinted Monitor"; Filename: "{uninstallexe}"
Name: "{autodesktop}\Vinted Monitor"; Filename: "{app}\vinted-monitor-desktop.exe"; WorkingDir: "{app}"

[Run]
Filename: "{app}\vinted-monitor-desktop.exe"; WorkingDir: "{app}"; Description: "Launch Vinted Monitor"; Flags: nowait postinstall skipifsilent
