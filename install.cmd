@echo off
REM Karya installer for Windows (amd64, arm64).
REM
REM   Command Prompt:
REM   curl -fsSL https://raw.githubusercontent.com/muthuishere/karya/main/install.cmd -o install.cmd && install.cmd
REM   PowerShell:
REM   irm https://raw.githubusercontent.com/muthuishere/karya/main/install.cmd -OutFile install.cmd; .\install.cmd
REM
REM Optional environment variables:
REM   KARYA_VERSION      Install a specific version (e.g. 0.1.7 or v0.1.7)
REM   KARYA_INSTALL_DIR  Destination directory (default: %LOCALAPPDATA%\karya\bin)

setlocal enabledelayedexpansion

set "REPO=muthuishere/karya"
if defined KARYA_INSTALL_DIR (
    set "INSTALL_DIR=%KARYA_INSTALL_DIR%"
) else (
    set "INSTALL_DIR=%LOCALAPPDATA%\karya\bin"
)

set "ARCH=amd64"
if /i "%PROCESSOR_ARCHITECTURE%"=="ARM64" set "ARCH=arm64"
if /i "%PROCESSOR_ARCHITEW6432%"=="ARM64" set "ARCH=arm64"

set "HAS_CURL=0"
where curl.exe >nul 2>&1 && set "HAS_CURL=1"

set "TMPDIR=%TEMP%\karya-install-%RANDOM%%RANDOM%"
mkdir "%TMPDIR%" || (
    echo karya install: failed to create temp directory >&2
    exit /b 1
)

if defined KARYA_VERSION (
    set "VER=%KARYA_VERSION%"
    if "!VER:~0,1!"=="v" set "VER=!VER:~1!"
    set "TAG=v!VER!"
) else (
    set "API_URL=https://api.github.com/repos/%REPO%/releases/latest"
    if "!HAS_CURL!"=="1" (
        curl.exe -fsSL "!API_URL!" -o "%TMPDIR%\release.json" 2>nul
    )
    if not exist "%TMPDIR%\release.json" (
        powershell -NoProfile -NonInteractive -Command "Invoke-WebRequest -UseBasicParsing -Uri '!API_URL!' -OutFile '%TMPDIR%\release.json'" || (
            echo karya install: failed to query latest release from GitHub >&2
            goto :fail
        )
    )
    for /f "usebackq delims=" %%T in (`powershell -NoProfile -NonInteractive -Command "(Get-Content -Raw '%TMPDIR%\release.json' | ConvertFrom-Json).tag_name"`) do set "TAG=%%T"
    if not defined TAG (
        echo karya install: could not determine latest release tag >&2
        goto :fail
    )
    set "VER=!TAG!"
    if "!VER:~0,1!"=="v" set "VER=!VER:~1!"
)

set "BASE_URL=https://github.com/%REPO%/releases/download/!TAG!"
call :download "!BASE_URL!/checksums.txt" "%TMPDIR%\checksums.txt" || goto :fail

call :checksum
if not defined EXPECTED if "!ARCH!"=="arm64" (
    REM Releases up to v0.1.8 have no arm64 build; Windows on ARM runs the amd64 one.
    set "ARCH=amd64"
    call :checksum
)
if not defined EXPECTED (
    echo karya install: checksum for !ARCHIVE! not found in checksums.txt >&2
    goto :fail
)

echo Downloading !ARCHIVE! (!TAG!)...
call :download "!BASE_URL!/!ARCHIVE!" "%TMPDIR%\!ARCHIVE!" || goto :fail

set "ACTUAL="
for /f "skip=1 delims=" %%H in ('certutil -hashfile "%TMPDIR%\!ARCHIVE!" SHA256') do (
    if not defined ACTUAL set "ACTUAL=%%H"
)
set "ACTUAL=!ACTUAL: =!"
if /i not "!ACTUAL!"=="!EXPECTED!" (
    echo karya install: SHA-256 mismatch for !ARCHIVE! >&2
    echo   expected: !EXPECTED! >&2
    echo   actual:   !ACTUAL! >&2
    goto :fail
)

powershell -NoProfile -NonInteractive -Command "Expand-Archive -Path '%TMPDIR%\!ARCHIVE!' -DestinationPath '%TMPDIR%\extracted' -Force" || (
    echo karya install: failed to extract !ARCHIVE! >&2
    goto :fail
)

if not exist "%TMPDIR%\extracted\karya.exe" (
    echo karya install: karya.exe not found in !ARCHIVE! >&2
    goto :fail
)

if not exist "%INSTALL_DIR%" mkdir "%INSTALL_DIR%" || (
    echo karya install: failed to create %INSTALL_DIR% >&2
    goto :fail
)
copy /y "%TMPDIR%\extracted\karya.exe" "%INSTALL_DIR%\karya.exe" >nul || (
    echo karya install: failed to copy karya.exe to %INSTALL_DIR% >&2
    goto :fail
)

REM The registry value is read and written as it is: [Environment] would replace
REM every %%NAME%% in the user's PATH by its value of today. Setting a variable
REM through [Environment] tells running programs that the environment changed.
powershell -NoProfile -NonInteractive -Command ^
  "$dir = $env:INSTALL_DIR; $k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true); $p = [string]$k.GetValue('Path', '', 'DoNotExpandEnvironmentNames'); $has = $p -split ';' | Where-Object { [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\') -eq $dir.TrimEnd('\') }; if (-not $has) { $kind = 'ExpandString'; if ($p) { $kind = $k.GetValueKind('Path') }; $k.SetValue('Path', ($p.TrimEnd(';') + ';' + $dir).TrimStart(';'), $kind); [Environment]::SetEnvironmentVariable('KARYA_PATH_CHANGED', '1', 'User'); [Environment]::SetEnvironmentVariable('KARYA_PATH_CHANGED', $null, 'User'); Write-Host ('Added ' + $dir + ' to user PATH (open a new terminal to use karya).') }"

echo Installed karya to %INSTALL_DIR%\karya.exe
"%INSTALL_DIR%\karya.exe" --version

rmdir /s /q "%TMPDIR%" >nul 2>&1
endlocal
exit /b 0

REM :checksum sets ARCHIVE for ARCH, and EXPECTED if the release has it.
:checksum
set "ARCHIVE=karya_!VER!_windows_!ARCH!.zip"
set "EXPECTED="
for /f "usebackq tokens=1,2" %%A in ("%TMPDIR%\checksums.txt") do (
    if "%%B"=="!ARCHIVE!" set "EXPECTED=%%A"
)
exit /b 0

:download
set "DL_URL=%~1"
set "DL_OUT=%~2"
if "!HAS_CURL!"=="1" (
    curl.exe -fsSL "%DL_URL%" -o "%DL_OUT%" && exit /b 0
)
powershell -NoProfile -NonInteractive -Command "Invoke-WebRequest -UseBasicParsing -Uri '%DL_URL%' -OutFile '%DL_OUT%'"
if errorlevel 1 (
    echo karya install: failed to download %DL_URL% >&2
    exit /b 1
)
exit /b 0

:fail
rmdir /s /q "%TMPDIR%" >nul 2>&1
endlocal
exit /b 1
