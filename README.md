# Archive Center 2

**[Archive Center 2 1.11.0](https://github.com/Flazer31/archive-center-2/releases/tag/v1.11.0)**

RisuAI와 PocketRisu에서 쓰는 장기 기억 도구예요. 대화가 길어져 앞부분이 요청에서 빠지기 시작하면, 지난 대화로 만들어 둔 기억 가운데 지금 장면에 필요한 것을 골라 요청에 함께 넣어요.

- **플러그인** `plugin/archive-center-2.js`: RisuAI에 넣는 얇은 연결부예요. 화면과 요청 전달만 맡아요.
- **백엔드** `go-service/`: 내 기기에서 도는 Go 프로그램이에요. 기억을 만들고, 고르고, 저장해요(MariaDB).

대화와 기억은 내 기기의 DB에 저장돼요. 모델 제공자에게는 기억을 만들거나 고를 때 필요한 대화와 기억만 보내요.

## 무엇을 하나요

| 기능 | 설명 |
|---|---|
| 기억 만들기 | 다음 입력이 들어올 때 앞 턴을 "평론가" 모델이 읽고 사건·사실·생각 기억으로 저장해요. 누가 아는지, 누구에게 숨기는지, 값이 어떻게 바뀌었는지도 남겨요. |
| 기억 넣기 | 요청마다 지금 장면과 이어지는 기억을 골라 예산(기본 일반 3,000자, 비밀 4,000자) 안에서 넣어요. 장면 날짜 전환과 요일 머리말, 무손실 고밀도 서식, 요청 수정 정규식(`editprocess`) 대응, 1M 최적화(Skip-Ahead)를 지원해요. |
| 비밀 보호 | 숨겨야 하는 기억은 비밀 구역으로 따로 넣고, 상속된 비밀 대상의 경계를 명확히 구분해 표시해요. 기억 상세 화면에서 직접 인지 설정(Direct)을 인물별로 추가·제거할 수 있어요. |
| 모델 연결·프리셋 | 다중 모델 프리셋·제공자별 암호화 키 보관, Flex 서비스 등급(`Service Tier`)·폴백, RisuAI 모델 릴레이(`runLLMModel`)를 지원해요. |
| 캐시 보호·진단 (선택) | 자동 캐시 안전 배치 가드, 동일 요청 재사용, 선택형 캐시 TTL 생존 가드(재시작 시 시계 유지) 및 브라우저 `fetchLogs` 캐시 모니터(최초 변경 주체 진단)를 제공해요. |
| 신체 추적 (선택) | 여성 인물의 월경 주기·임신·출산·산후 회복을 이야기 날짜로 계산해 넣어요. 대화에서 여성 인물 자동 찾기·직접 추가·추적 제외를 지원하며, 관측 없는 인물의 주기 문구 개입을 억제해요. 기본은 꺼져 있어요. |
| 고르기 방식 (선택) | 판정 모델이나 AI에게 한 번 더 물어 관계없는 기억을 빼는 "전처리". 기본은 꺼져 있어요. |
| 서사 지원 (선택) | 이어지는 점을 짧게 정리하는 서사 가이드, 입력을 다듬는 입력 개선. 기본은 꺼져 있어요. |
| 기억·채팅 관리 | 기억 보기·고치기·고정·억제, 이름 일괄 합치기·되돌리기, 채팅 복사·이동·앞부분 과거 이어붙이기(마지막 미확정 턴 자동 확정 포함), 무엇이 왜 들어갔는지 보기. |

## 현재 버전

이 소스의 버전은 **1.11.0**이에요. 사용 중인 버전은 플러그인 표시와 AC2 설정의 '상태' 탭에서 확인하고, 플러그인과 백엔드는 같은 릴리스의 것을 맞춰 쓰세요.

## 설치

### 한 줄 설치 (Linux·macOS·Termux)

Linux x64/arm64, macOS Intel/Apple Silicon, Termux에서는 터미널에 아래 명령을 넣어요.

```sh
curl -fsSL https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install.sh | sh
```

기기에 맞는 패키지를 받아 SHA-256을 확인하고 `~/archive-center2/ac2-<버전>`에 풀어 바로 시작해요. 새 설치 전용이고, 같은 버전 폴더가 있으면 아무것도 바꾸지 않고 멈춰요. 다음부터는 그 폴더의 `01_AC2_start.sh`(macOS는 `01_AC2_start.command`)로 시작해요. 버전을 지정하려면 아래처럼 써요.

```sh
curl -fsSL https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install.sh | sh -s -- --version 1.11.0
```

시작한 뒤에는 아래 ZIP 설치의 3번부터 이어 가세요.

### 한 줄 설치 (Windows)

Windows PowerShell에 아래 명령을 넣어요.

```powershell
irm https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install-windows.ps1 | iex
```

Windows 패키지를 받아 SHA-256을 확인하고 `%USERPROFILE%\archive-center2\ac2-<버전>`에 풀어 바로 시작해요. 새 설치 전용이고, 같은 버전 폴더가 있으면 아무것도 바꾸지 않고 멈춰요. 다음부터는 그 폴더의 `01_AC2_시작.cmd`로 시작해요. 버전을 지정하려면 아래처럼 써요.

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install-windows.ps1))) -Version 1.11.0
```

시작한 뒤에는 아래 ZIP 설치의 3번부터 이어 가세요.

### ZIP으로 설치

1. [최신 버전 다운로드](https://github.com/Flazer31/archive-center-2/releases/latest)에서 내 운영체제에 맞는 ZIP을 받아 **새 폴더**에 풀어요.

   | 운영체제 | 파일 | 시작 |
   |---|---|---|
   | Windows x64 | `ac2-1.11.0-windows-amd64.zip` | `01_AC2_시작.cmd` 두 번 클릭 |
   | Linux x64 / arm64 | `ac2-1.11.0-linux-amd64.zip` / `-linux-arm64.zip` | `sh 01_AC2_start.sh` |
   | macOS Intel / Apple Silicon | `ac2-1.11.0-darwin-amd64.zip` / `-darwin-arm64.zip` | `01_AC2_start.command` |
   | Termux arm64 | `ac2-1.11.0-android-arm64.zip` | `sh 01_AC2_start.sh` (Termux 홈 폴더 안에서) |

   `bin` 폴더의 실행 파일을 직접 실행하지 마세요.

2. 첫 시작 때 DB를 준비해요.
   - Windows: MariaDB(약 100MB)를 `%LOCALAPPDATA%\ArchiveCenter2\runtime` 아래에 한 번만 내려받아요.
   - 그 밖: MariaDB 10.6.18 이상(10.11은 10.11.8, 11.4는 11.4.2 이상)을 패키지 관리자로 준비해요. 관리자 암호를 물을 수 있어요.
   - 외부(비관리형) MariaDB를 직접 연결해 아주 긴 채팅을 쓰신다면 서버의 `max_allowed_packet`을 `256M` 이상으로 설정해 두세요(관리형 모드는 자동으로 `256M` 적용).

3. RisuAI 플러그인 화면의 **+** 버튼으로 설치 폴더의 `archive-center-2.js`를 가져오고, 채팅 ≡ 메뉴의 "Archive Center 2"로 설정을 열어 연결 탭에 백엔드 주소를 넣어요. 같은 PC라면 `http://127.0.0.1:28190`이에요.
   - 첫 연결 자동 토큰 받기는 신뢰된 RisuAI·로컬·사설망 주소와 네이티브 연결만 허용해요. 자체 공개 도메인에 띄운 웹 RisuAI에서 처음 연결할 때는 시작 창이나 공용 data의 `token.txt`에 있는 토큰을 한 번 붙여 넣어 연결하세요.

4. AC2 설정의 '모델' 탭에서 평론가(기억을 만드는 모델)와 임베딩의 제공자·모델·키를 넣거나(평론가·전처리·판정·서술 가이드는 RisuAI 모델 릴레이 선택 또는 프리셋 적용 가능) 연결 시험을 해요.

5. 대화를 진행하면 돼요. 기억은 다음 입력이 들어올 때 앞 턴의 것을 만들고, 대화가 한 번에 보내는 범위(RisuAI 최대 컨텍스트)를 넘어선 뒤부터 요청에 들어가요. 그 전에도 기억은 만들어 두고 있어요. 긴 문맥에 약한 모델이라면 최대 컨텍스트를 AC2 몫(기본 일반 3,000자·비밀 4,000자)만큼 낮춰 두세요.

자세한 순서와 문제 해결은 릴리스에 함께 있는 `AC2-1.11.0-guide-ko.txt`를 보세요.

## 데이터와 업데이트

- data(기억·설정·키·토큰)는 프로그램 폴더 밖 공용 위치에 있어요(Windows: `%LOCALAPPDATA%\ArchiveCenter2\data`). 프로그램 폴더를 지워도 남아요.
- 새 설치의 기본 일반 기억 예산은 `3,000자`(비밀 `4,000자`)이며, 기존에 저장해 둔 사용자 예산 설정은 그대로 존중돼요(자동 변경하지 않아요).
- API 키는 가려진 채 암호화해 저장해요. data 폴더와 토큰 파일은 다른 사람에게 보내지 마세요.
- 설정의 '업데이트' 탭에서 「업데이트 확인」을 누르면 GitHub 저장소(`Flazer31/archive-center-2`)의 최신 릴리스를 확인해요. 새 버전이 있으면 「지금 업데이트」로 내려받아 적용한 뒤 다시 시작해요. 실패하면 이전 프로그램으로 되돌려요.
- 버튼을 누를 때만 GitHub에 접속하고 자동으로 확인하지 않아요. data는 그대로 이어져요. 플러그인 파일(`archive-center-2.js`)은 RisuAI·PocketRisu 플러그인 화면의 업데이트 버튼이나 **+** 버튼으로 바꿔요. 업데이트를 찾지 않게 하려면 환경변수 `AC2_UPDATE_GITHUB_REPO=off`를 설정하세요.
- 기본 설정은 모든 주소에서 연결을 받아요. 이 PC에서만 받게 하려면 시작 파일 뒤에 `-listen 127.0.0.1`을 붙이세요.
- 기본 포트 28190을 다른 프로그램이 쓰고 있으면 시작 파일 뒤에 `-port 28191`처럼 붙여 바꿔요.

## 1.10.0으로 되돌아가기

1.11.0에 문제가 있으면 1.10.0(또는 1.8.0~1.9.0)으로 돌아갈 수 있어요. 1.11.0은 1.10.0 DB 표 구조를 바꾸지 않았어요.

1. 실행 중인 1.11.0을 꺼요(Windows는 `02_AC2_종료.cmd`).
2. 이전 버전 실행 파일을 준비해 시작해요.
   - 앱 내부 업데이트(「지금 업데이트」)로 1.11.0을 적용했다면 기존 폴더 안의 실행 파일이 이미 1.11.0으로 바뀌어 있어요. 이 경우 [1.10.0 릴리스](https://github.com/Flazer31/archive-center-2/releases/tag/v1.10.0)의 ZIP을 내려받아 **별도 새 폴더**에 풀어 실행하세요(한 줄 설치를 쓰려면 기존 폴더를 먼저 다른 이름으로 옮기거나 지워야 덮어쓰기 방지 오류를 피할 수 있어요).
   - 1.11.0을 별도 새 폴더에 설치했고 기존 1.10.0 실행 폴더가 그대로 남아 있다면 그 폴더의 시작 파일을 실행해요.
   - 기존 폴더가 없다면 한 줄 설치로 1.10.0을 새로 받을 수 있어요.
     - Windows: `& ([scriptblock]::Create((irm https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install-windows.ps1))) -Version 1.10.0`
     - Linux·macOS·Termux: `curl -fsSL https://raw.githubusercontent.com/Flazer31/archive-center-2/main/install.sh | sh -s -- --version 1.10.0`
3. RisuAI 플러그인 화면의 **+** 버튼으로 1.10.0의 `archive-center-2.js`를 다시 가져와요.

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
node --test tools/plugin-sim.test.cjs plugin/tests/phase5-111.test.cjs
```

## 의견

문제나 의견은 Issues로 보내 주세요. 릴리스의 `AC2-feedback-form-ko.txt`를 쓰면 필요한 정보를 빠뜨리지 않아요. 토큰·API 키·개인 대화 원문은 넣지 마세요.

## 라이선스

Mozilla Public License 2.0이에요. `LICENSE`, `NOTICE`, `THIRD_PARTY_NOTICES`, `licenses/`를 보세요.
