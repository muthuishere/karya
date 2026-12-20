@echo off
REM Karya installer for Windows (amd64).
REM
REM   curl -fsSL https://raw.githubusercontent.com/muthuishere/karya/main/install.cmd -o install.cmd && install.cmd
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

set "ARCHIVE=karya_!VER!_windows_amd64.zip"
set "BASE_URL=https://github.com/%REPO%/releases/download/!TAG!"

echo Downloading !ARCHIVE! (!TAG!)...
call :download "!BASE_URL!/!ARCHIVE!" "%TMPDIR%\!ARCHIVE!" || goto :fail
call :download "!BASE_URL!/checksums.txt" "%TMPDIR%\checksums.txt" || goto :fail

set "EXPECTED="
for /f "usebackq tokens=1,2" %%A in ("%TMPDIR%\checksums.txt") do (
    if "%%B"=="!ARCHIVE!" set "EXPECTED=%%A"
)
if not defined EXPECTED (
    echo karya install: checksum for !ARCHIVE! not found in checksums.txt >&2
    goto :fail
)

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

powershell -NoProfile -NonInteractive -Command ^
  "$dir = '%INSTALL_DIR%'; $p = [Environment]::GetEnvironmentVariable('Path', 'User'); if (-not $p) { $p = '' }; $parts = $p -split ';' | Where-Object { $_ -ne '' }; if ($parts -notcontains $dir) { [Environment]::SetEnvironmentVariable('Path', (($parts + $dir) -join ';'), 'User'); Write-Host ('Added ' + $dir + ' to user PATH (open a new terminal to use karya).') }"

echo Installed karya to %INSTALL_DIR%\karya.exe
"%INSTALL_DIR%\karya.exe" --version

rmdir /s /q "%TMPDIR%" >nul 2>&1
endlocal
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
