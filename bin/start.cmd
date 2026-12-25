@echo off
setlocal DisableDelayedExpansion
if defined AC2_START_CONSOLE goto console_owner
chcp 65001 >nul
echo Archive Center 2 백엔드를 시작합니다. 이 창을 닫으면 백엔드가 꺼집니다.
set "AC2_SCRIPT_DIR=%~dp0"
pushd "%AC2_SCRIPT_DIR%.."
set "AC2_LOG_DATA=%AC2_DATA_DIR%"
if defined AC2_LOG_DATA goto data_selected
set "AC2_LOG_DATA=%LOCALAPPDATA%\ArchiveCenter2\data"
if defined LOCALAPPDATA goto data_selected
set "AC2_LOG_DATA=%USERPROFILE%\AppData\Local\ArchiveCenter2\data"
if not defined USERPROFILE set "AC2_LOG_DATA="
:data_selected
set "AC2_LOG_AT=1"
call :find_joined_log_values %*
call :select_log_data %*
if not defined AC2_LOG_DATA goto log_fallback
for %%I in ("%AC2_LOG_DATA%") do set "AC2_LOG_DATA=%%~fI"
set "AC2_LOG_DIR=%AC2_LOG_DATA%\logs"
set "AC2_START_LOG=%AC2_LOG_DIR%\start-%RANDOM%-%RANDOM%.log"
if not exist "%AC2_LOG_DIR%" mkdir "%AC2_LOG_DIR%" 2>nul
>"%AC2_START_LOG%" 2>nul echo(Archive Center 2 백엔드를 시작합니다. 이 창을 닫으면 백엔드가 꺼집니다.
if exist "%AC2_START_LOG%" goto log_ready
:log_fallback
set "AC2_LOG_DIR=%TEMP%\ArchiveCenter2-start-logs"
if not exist "%AC2_LOG_DIR%" mkdir "%AC2_LOG_DIR%" 2>nul
set "AC2_START_LOG=%AC2_LOG_DIR%\start-%RANDOM%-%RANDOM%.log"
>"%AC2_START_LOG%" 2>nul echo(Archive Center 2 백엔드를 시작합니다. 이 창을 닫으면 백엔드가 꺼집니다.
if not exist "%AC2_START_LOG%" set "AC2_START_LOG="
if not defined AC2_START_LOG goto log_ready
echo 안내: 자료 폴더에 시작 로그를 쓸 수 없어 임시 폴더에 남깁니다. 진단 보고서에는 이 로그가 들어가지 않습니다. 문제를 알릴 때 아래의 시작 로그 파일도 함께 보내 주세요.
>>"%AC2_START_LOG%" echo(안내: 자료 폴더에 시작 로그를 쓸 수 없어 임시 폴더에 남깁니다. 진단 보고서에는 이 로그가 들어가지 않습니다. 문제를 알릴 때 이 파일도 함께 보내 주세요.
:log_ready
echo [시작] PowerShell 시작
if defined AC2_START_LOG >>"%AC2_START_LOG%" echo([시작] PowerShell 시작
rem START /B gives this waiting CMD an ignored Ctrl+C disposition. PowerShell
rem re-enables Ctrl+C for itself and Go; CMD can then always do the final pause
rem without a separate batch-cancellation question.
set "AC2_START_CONSOLE=1"
start "" /b "%ComSpec%" /d /c call "%~f0" %*
set "AC2_EXIT=%ERRORLEVEL%"
if "%AC2_EXIT%"=="0" exit /b 0
set "AC2_START_CONSOLE="
:console_owner
rem Load the complete continuation before the updater can replace this script.
(
    if defined AC2_START_CONSOLE (
        "%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -ExecutionPolicy Bypass -File "%AC2_SCRIPT_DIR%start.ps1" %*
        call set "AC2_EXIT=%%ERRORLEVEL%%"
    )
    setlocal EnableDelayedExpansion
    if not "!AC2_EXIT!"=="0" (
        echo 오류: 시작 명령에서 멈췄습니다. 종료 코드: !AC2_EXIT!
        echo PowerShell 실행 파일: !SystemRoot!\System32\WindowsPowerShell\v1.0\powershell.exe
        echo 시작 스크립트: !AC2_SCRIPT_DIR!start.ps1
        echo PowerShell 또는 실행 파일을 열 수 없으면 압축 해제 상태와 백신 차단·격리를 확인해 주세요.
        if defined AC2_START_LOG >>"!AC2_START_LOG!" echo(오류: 시작 명령에서 멈췄습니다. 종료 코드: !AC2_EXIT!
        if defined AC2_START_LOG >>"!AC2_START_LOG!" echo(PowerShell 실행 파일: !SystemRoot!\System32\WindowsPowerShell\v1.0\powershell.exe
        if defined AC2_START_LOG >>"!AC2_START_LOG!" echo(시작 스크립트: !AC2_SCRIPT_DIR!start.ps1
        if defined AC2_START_LOG >>"!AC2_START_LOG!" echo(PowerShell 또는 실행 파일을 열 수 없으면 압축 해제 상태와 백신 차단·격리를 확인해 주세요.
        if defined AC2_START_LOG echo 시작 로그: !AC2_START_LOG!
        if defined AC2_START_LOG >>"!AC2_START_LOG!" echo(시작 로그: !AC2_START_LOG!
    )
    echo 창을 닫으려면 아무 키나 누르세요.
    if defined AC2_START_LOG >>"!AC2_START_LOG!" echo(창을 닫으려면 아무 키나 누르세요.
    pause >nul
    popd
    exit /b !AC2_EXIT!
)

:select_log_data
rem As Go reads its flags, like start.sh and start.ps1: they end at "--", "-" or
rem a word, and the value of a flag is not a flag. CMD passes an unquoted
rem -flag=value on as two arguments, a quoted one as one. AC2_LOG_AT is the
rem number of the argument read.
if "%~1"=="" exit /b
set "AC2_LOG_ARGUMENT=%~1"
if not "%AC2_LOG_ARGUMENT:~0,1%"=="-" exit /b
if "%AC2_LOG_ARGUMENT%"=="-" exit /b
if "%AC2_LOG_ARGUMENT%"=="--" exit /b
if "%AC2_LOG_ARGUMENT%"=="-data" goto next_log_data
if "%AC2_LOG_ARGUMENT%"=="--data" goto next_log_data
set "AC2_LOG_FLAG="
for /f "tokens=1 delims==" %%A in ("%AC2_LOG_ARGUMENT%") do set "AC2_LOG_FLAG=%%A"
if not "%AC2_LOG_FLAG%"=="%AC2_LOG_ARGUMENT%" goto inline_log_value
for %%F in (managed update-managed migration-only) do (
    if "%AC2_LOG_ARGUMENT%"=="-%%F" goto log_switch
    if "%AC2_LOG_ARGUMENT%"=="--%%F" goto log_switch
)
shift
shift
set /a AC2_LOG_AT+=2 >nul
goto select_log_data
:inline_log_value
if "%AC2_LOG_ARGUMENT:~0,6%"=="-data=" set "AC2_LOG_DATA=%AC2_LOG_ARGUMENT:~6%"
if "%AC2_LOG_ARGUMENT:~0,7%"=="--data=" set "AC2_LOG_DATA=%AC2_LOG_ARGUMENT:~7%"
shift
set /a AC2_LOG_AT+=1 >nul
goto select_log_data
:log_switch
rem -managed=false is one flag; the word of "-managed false" ends the flags
set "AC2_LOG_STEP=1"
for %%N in (%AC2_LOG_JOINED%) do if "%%N"=="%AC2_LOG_AT%" set "AC2_LOG_STEP=2"
shift
if "%AC2_LOG_STEP%"=="2" shift
set /a AC2_LOG_AT+=AC2_LOG_STEP >nul
goto select_log_data
:next_log_data
set "AC2_LOG_DATA=%~2"
shift
shift
set /a AC2_LOG_AT+=2 >nul
goto select_log_data

:find_joined_log_values
rem AC2_LOG_JOINED: the numbers of the arguments a lone "=" joins to the next.
set "AC2_LOG_JOINED="
set AC2_LOG_RAW=%*
if not defined AC2_LOG_RAW exit /b
setlocal EnableDelayedExpansion
set "QUOTE=""
set "QUOTED="
set "GAP= "
set "AT=0"
set "JOINED="
for /L %%I in (0,1,8191) do (
    set "CH=!AC2_LOG_RAW:~%%I,1!"
    if defined CH (
        set "DELIM="
        if not defined QUOTED for %%D in (" " "	" "," ";" "=") do if "!CH!"==%%D set "DELIM=1"
        if defined DELIM (
            set "GAP=!GAP!!CH!"
        ) else (
            if defined GAP (
                if "!GAP!"=="=" set "JOINED=!JOINED! !AT!"
                set /a AT+=1 >nul
                set "GAP="
            )
            if "!CH!"=="!QUOTE!" if defined QUOTED (set "QUOTED=") else set "QUOTED=1"
        )
    )
)
endlocal & set "AC2_LOG_JOINED=%JOINED%"
exit /b
