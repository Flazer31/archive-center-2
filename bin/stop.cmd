@echo off
rem Options such as -data X are passed on unchanged, as start.cmd does.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0stop.ps1" %*
if errorlevel 1 pause
