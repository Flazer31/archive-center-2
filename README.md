# Archive Center 2

**[Archive Center 2 1.6.1](https://github.com/Flazer31/archive-center-2/releases/tag/v1.6.1)**

RisuAI와 PocketRisu에서 쓰는 장기 기억 도구예요. 대화가 길어져 앞부분이 요청에서 빠지기 시작하면, 지난 대화로 만들어 둔 기억 가운데 지금 장면에 필요한 것을 골라 요청에 함께 넣어요.

- **플러그인** `plugin/archive-center-2.js`: RisuAI에 넣는 얇은 연결부예요. 화면과 요청 전달만 맡아요.
- **백엔드** `go-service/`: 내 기기에서 도는 Go 프로그램이에요. 기억을 만들고, 고르고, 저장해요(MariaDB).

대화와 기억은 내 기기의 DB에 저장돼요. 모델 제공자에게는 기억을 만들거나 고를 때 필요한 대화와 기억만 보내요.

## 무엇을 하나요

| 기능 | 설명 |
|---|---|
| 기억 만들기 | 다음 입력이 들어올 때 앞 턴을 "평론가" 모델이 읽고 사건·사실·생각 기억으로 저장해요. 누가 아는지, 누구에게 숨기는지, 값이 어떻게 바뀌었는지도 남겨요. |
| 기억 넣기 | 요청마다 지금 장면과 이어지는 기억을 골라 예산(기본 일반 2,000자, 비밀 4,000자) 안에서 넣어요. |
| 비밀 보호 | 숨겨야 하는 기억은 비밀 구역으로 따로 넣고, 누구에게 숨기는지 표시해요. |
| 신체 추적 (선택) | 여성 인물의 월경 주기·임신·출산을 이야기 날짜로 계산해 넣어요. 기본은 꺼져 있어요. |
| 고르기 방식 (선택) | 판정 모델이나 AI에게 한 번 더 물어 관계없는 기억을 빼는 "전처리". 기본은 꺼져 있어요. |
| 서사 지원 (선택) | 이어지는 점을 짧게 정리하는 서사 가이드, 입력을 다듬는 입력 개선. 기본은 꺼져 있어요. |
| 기억 관리 | 기억을 보고 고치고 지우기, 항상 넣기(고정)·넣지 않기(억제), 무엇이 왜 들어갔는지 보기. |

## 현재 버전

이 저장소의 버전은 **1.6.1**이에요. 1.6.0에서 바뀐 점과 올리는 방법은 [1.6.1 릴리스](https://github.com/Flazer31/archive-center-2/releases/tag/v1.6.1)에 있어요. 사용 중인 버전은 플러그인 표시와 AC2 설정의 '상태' 탭에서 확인하고, 플러그인과 백엔드는 같은 릴리스의 것을 맞춰 쓰세요.

## 설치

### 한 줄 설치 (Linux·macOS·Termux)

Linux x64/arm64, macOS Intel/Apple Silicon, Termux에서는 터미널에 아래 명령을 넣어요.

```sh
curl -fsSL https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install.sh | sh
```

기기에 맞는 패키지를 받아 SHA-256을 확인하고 `~/archive-center2/ac2-<버전>`에 풀어 바로 시작해요. 새 설치 전용이고, 같은 버전 폴더가 있으면 아무것도 바꾸지 않고 멈춰요. 다음부터는 그 폴더의 `01_AC2_start.sh`(macOS는 `01_AC2_start.command`)로 시작해요. 버전을 지정하려면 아래처럼 써요.

```sh
curl -fsSL https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install.sh | sh -s -- --version 1.6.1
```

실제 Linux·macOS·Termux 기기에서는 확인하지 못했어요. 시작한 뒤에는 아래 3번부터 이어 가세요.

### 한 줄 설치 (Windows)

PowerShell에 아래 명령을 넣어요.

```powershell
irm https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install-windows.ps1 | iex
```

Windows 패키지를 받아 SHA-256을 확인하고 `%USERPROFILE%\archive-center2\ac2-<버전>`에 풀어 바로 시작해요. 새 설치 전용이고, 같은 버전 폴더가 있으면 아무것도 바꾸지 않고 멈춰요. 다음부터는 그 폴더의 `01_AC2_시작.cmd`로 시작해요. 버전을 지정하려면 아래처럼 써요.

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install-windows.ps1))) -Version 1.6.1
```

시작한 뒤에는 아래 3번부터 이어 가세요.

### ZIP으로 설치

1. [최신 버전 다운로드](https://github.com/Flazer31/archive-center-2/releases/latest)에서 내 운영체제에 맞는 ZIP을 받아 **새 폴더**에 풀어요.

   | 운영체제 | 파일 | 시작 |
   |---|---|---|
   | Windows x64 | `ac2-1.6.1-windows-amd64.zip` | `01_AC2_시작.cmd` 두 번 클릭 |
   | Linux x64 / arm64 | `ac2-1.6.1-linux-amd64.zip` / `-linux-arm64.zip` | `sh 01_AC2_start.sh` |
   | macOS Intel / Apple Silicon | `ac2-1.6.1-darwin-amd64.zip` / `-darwin-arm64.zip` | `01_AC2_start.command` |
   | Termux arm64 | `ac2-1.6.1-android-arm64.zip` | `sh 01_AC2_start.sh` (Termux 홈 폴더 안에서) |

   `bin` 폴더의 실행 파일을 직접 실행하지 마세요. Windows 외에는 해당 OS에서 실제로 실행해 보지 못했어요.

2. 첫 시작 때 DB를 준비해요.
   - Windows: MariaDB(약 100MB)를 `%LOCALAPPDATA%\ArchiveCenter2\runtime` 아래에 한 번만 내려받아요.
   - 그 밖: MariaDB 10.6.18 이상(10.11은 10.11.8, 11.4는 11.4.2 이상)을 패키지 관리자로 준비해요. 관리자 암호를 물을 수 있어요.

3. RisuAI 플러그인 화면의 **+** 버튼으로 설치 폴더의 `archive-center-2.js`를 가져오고, 채팅 ≡ 메뉴의 "Archive Center 2"로 설정을 열어 연결 탭에 백엔드 주소를 넣어요. 같은 PC라면 `http://127.0.0.1:28190`이에요.

4. AC2 설정의 '모델' 탭에서 평론가(기억을 만드는 모델)와 임베딩의 제공자·모델·키를 넣고 연결 시험을 해요.

5. 대화를 진행하면 돼요. 기억은 다음 입력이 들어올 때 앞 턴의 것을 만들고, 대화가 한 번에 보내는 범위(RisuAI 최대 컨텍스트)를 넘어선 뒤부터 요청에 들어가요. 그 전에도 기억은 만들어 두고 있어요. 긴 문맥에 약한 모델이라면 최대 컨텍스트를 AC2 몫(기본 일반 2,000자·비밀 4,000자)만큼 낮춰 두세요.

자세한 순서와 문제 해결은 릴리스에 함께 있는 `AC2-1.6.1-guide-ko.txt`를 보세요.

## 데이터와 업데이트

- data(기억·설정·키·토큰)는 프로그램 폴더 밖 공용 위치에 있어요(Windows: `%LOCALAPPDATA%\ArchiveCenter2\data`). 프로그램 폴더를 지워도 남아요.
- API 키는 가려진 채 암호화해 저장해요. data 폴더와 토큰 파일은 다른 사람에게 보내지 마세요.
- 설정의 '업데이트' 탭에서 「업데이트 확인」을 누르면 GitHub 저장소(`Flazer31/archive-center-2`)의 최신 릴리스를 확인해요. 새 버전이 있으면 「지금 업데이트」로 내려받아 적용한 뒤 다시 시작해요. 실패하면 이전 프로그램으로 되돌려요.
- 버튼을 누를 때만 GitHub에 접속하고 자동으로 확인하지 않아요. data는 그대로 이어져요. 플러그인 파일(`archive-center-2.js`)은 따로 바꿔요. 1.5부터는 RisuAI·PocketRisu 플러그인 화면의 업데이트 버튼으로 받을 수 있고(1.4에서 올 때는 한 번 **+** 버튼으로 가져오기), **+** 버튼으로 다시 가져와도 돼요. 새 ZIP을 새 폴더에 풀어 실행하는 방법도 쓸 수 있어요. 업데이트를 찾지 않게 하려면 환경변수 `AC2_UPDATE_GITHUB_REPO=off`를 설정하세요.
- 오류와 로그는 그대로 보여 주고 API 키·토큰·비밀번호 값만 가려요. 등록되지 않은 오류도 백엔드가 보낸 코드와 설명을 함께 보여 줘요.
- 기본 설정은 모든 주소에서 연결을 받아요. 이 PC에서만 받게 하려면 시작 파일 뒤에 `-listen 127.0.0.1`을 붙이세요.
- 기본 포트 28190을 다른 프로그램이 쓰고 있으면 시작 파일 뒤에 `-port 28191`처럼 붙여 바꿔요. 시작할 때마다 붙이고, 연결 탭 주소도 같은 번호로 바꾸세요.

## 1.4로 되돌아가기

1.5에 문제가 있으면 1.4로 돌아갈 수 있어요. 1.5는 DB 구조를 바꾸지 않았어요. 다만 1.4가 1.5에서 만든 기억을 읽는 것은 실제로 돌려 확인하지 못했어요.

1. 실행 중인 1.5를 꺼요(Windows는 `02_AC2_종료.cmd`).
2. 1.4 폴더가 남아 있으면 그 폴더의 시작 파일을 실행해요. 없으면 1.4를 새로 설치해요.
   - Windows: `& ([scriptblock]::Create((irm https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install-windows.ps1))) -Version 1.4.0`
   - Linux·macOS·Termux: `curl -fsSL https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install.sh | sh -s -- --version 1.4.0`
   - 또는 [1.4.0 릴리스](https://github.com/Flazer31/archive-center-2/releases/tag/v1.4.0)의 ZIP을 새 폴더에 풀어요.
3. RisuAI 플러그인 화면의 **+** 버튼으로 1.4의 `archive-center-2.js`를 다시 가져와요.

다시 1.5로 올 때도 같은 방법으로 1.5를 시작하고 1.5의 `archive-center-2.js`를 가져오면 돼요.

## 알려진 제한

- 오래전 기억 가운데 필요한 것을 못 가져오는 경우가 있어요.
- 요청에 실린 최근 대화(몇 턴 전 일 포함)는 기억으로 다시 넣지 않고 원문에 맡겨요.
- 비밀마다 누가 모르는지·누구에게 숨기는지와 무엇이 비밀인지를 보여 줘요. 비밀을 다시 말하는 기억의 보호는 시험용 대화에서 확인했고, 실제 긴 채팅에서는 아직이에요.
- 비밀 기억이 필요 이상으로 들어가는 경우가 있어요.
- 긴 채팅에서는 평론가 요청을 기본 50,000자 안으로 줄여 보내므로 오래된 기억 일부가 빠진 채로 새 기억을 만들 수 있어요(비밀 보호가 붙은 기억은 빠지지 않아요).
- NanoGPT, Gemini Decision, OpenRouter는 실제 서비스로 호출해 확인하지 못했어요.
- 응답이 아주 긴 턴(2만 자 이상)은 나눠 읽게 바뀌었지만, 효과는 장면 하나에서만 확인했어요.
- 전처리 AI는 요청마다 최근 대화 전문을 보내서 입력이 커요.
- 신체 추적은 이야기 안에서 태어난 딸도 어릴 때부터 주기를 계산해요.
- 일부 화면과 기능은 실제 RisuAI·PocketRisu 화면에서 확인이 덜 됐어요. 모바일 진행 표시 수정도 실제 휴대폰에서는 아직이에요. 플러그인 업데이트 버튼은 다음 판이 나와야 실제로 확인할 수 있어요.

전체 목록은 `AC2-1.6.1-guide-ko.txt`의 "알려진 제한"에 있어요.

## 소스에서 빌드

Go 1.26.5 이상이 필요해요.

```bash
cd go-service
go build ./cmd/ac2 ./cmd/ac2-updater
```

시험은 MariaDB 10.6.18 이상(10.11은 10.11.8, 11.4는 11.4.2 이상)이 필요해요. 시험용 DB 주소를 환경 변수로 넘겨요(시험마다 DB를 만들고 지우니 빈 시험용 서버를 쓰세요).

```bash
cd go-service
AC2_TEST_MARIADB_DSN='root@tcp(127.0.0.1:33333)/' go test ./...
```

```bash
node --test tools/plugin-sim.test.cjs
```

## 의견

문제나 의견은 Issues로 보내 주세요. 릴리스의 `AC2-feedback-form-ko.txt`를 쓰면 필요한 정보를 빠뜨리지 않아요. 토큰·API 키·개인 대화 원문은 넣지 마세요.

## 라이선스

Mozilla Public License 2.0이에요. `LICENSE`, `NOTICE`, `THIRD_PARTY_NOTICES`, `licenses/`를 보세요.
