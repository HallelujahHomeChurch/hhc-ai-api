# ai-chat 工具契約 v1

## 分工

使用者直接在 Open WebUI 聊天輸入需求。原生 Function Calling 會探索本人可用的 MCP 與 Skills，由模型調用並依回傳結果繼續回答。Ezra 是共用人格。

- AI API 處理模型選擇、供應商認證、額度、計費、用量及既有資料責任。推論端接受標準 function tools 和結果訊息，不持有 MCP 認證。LINE 和 CMS 繼續使用自己的服務身分。
- Open WebUI 使用原生工具伺服器 `server:mcp:hhc`。account 在 loopback 提供 MCP，使用目前的 WebUI session 查驗本人、HHC 角色及授權；外部 OAuth 延用本人已授權的加密連結。
- 服務擁有者提供遠端 Streamable HTTP 及 tools/list、tools/call。業務驗權、執行和稽核由服務負責。

## 新增相容工具

1. 在共用 Skills 發布經核准的文字規則。記下平台分配的共用 ID。私人副本不能用來取得授權。下架或更新後，舊確認失效。
2. 經過目的地與權限審查，將登錄資料交給部署管理者。僅 account 掛載受保護的 `/run/secrets/hhc-mcp/catalog.json`。未掛載時不啟用，檔案異常時拒絕查詢。目錄是 JSON 陣列，每項如下。禁止把實際設定、憑證或人員資料提交到 Git。

| 欄位 | 內容 |
|---|---|
| ID、Label | 不重複的工具代碼與可辨識的短名稱 |
| Skill | 已發布的共用 Skill ID |
| Role | user 允許已獲 AI 授權的同工和全域管理員，admin 只允許全域管理員 |
| Endpoint、Token、Auth | 核准的 HTTPS 位址，路徑以 /mcp 結尾。Auth 預設 bearer，也可使用 api-key（X-API-Key）。限專用唯讀憑證。不得使用既有 AI API、WebUI、NAS 或工作機憑證 |
| Tool | 指定遠端工具名稱，須在第一頁清單內，要求 readOnlyHint 且拒絕 destructiveHint 為真。提示不能代替伺服器權限，須另驗證唯讀認證確實沒有寫權 |
| Choices | 1 至 64 組完整參數物件，每組最多八個字串別名。無參數用 [{}]。不允許自由輸入網址、IP、檔案內容或指令 |

3. 首次掛載需要受保護的部署預覽和權限驗收。以後已相容的工具更新登錄資料和 Skill 即可，無須修改 AI API 或為每個工具新增路由。程式每次重讀已掛載版本。雲端固定版本換版仍需受控發布，沒有自動輪替。新認證協定、寫入、二進位檔和非同步作業需擴充平台契約。此版沒有 OneDrive 寫權，也沒有安裝正式 MCP Server。

4. 全域管理員在「教會設定與服務 → MCP 管理」選取已核准的網址、認證設定檔及工具。測試探索只檢查共用 Skill 和遠端工具清單。個人 OAuth 只檢查設定檔，不會替同工授權。指定開放對象並確認後才生效。管理員可將 user 收緊為 admin，不能放寬原本只限 admin 的工具。
5. 所有工具預設停用。啟用時再次檢查，停用不依賴遠端可用。切換時以資料庫版本拒絕舊頁覆蓋，每次變更會作廢所有待確認的查詢及尚未完成的 OAuth 回呼。已發出的請求無法收回，回傳時再次驗權。停用保留個人連結，原持有人在設定檔仍存在時可從「我的連結」解除。移除設定檔前應先處理既有連結。
6. 管理介面只接受目錄的 ID 和角色，不能貼入任意網址、密鑰或指令。新增目的地、輸入選項或認證需換受保護的目錄版本。只有共用 Skill 的發布、既有項目的啟停及收緊或恢復角色可完全在網頁完成。私人 Skill 只能整理提示內容。

## 原生工具調度

| 工具 | 角色與行為 |
|---|---|
| NAS | user、admin 在 12 個核准的唯讀目錄搜尋及讀取，文件代碼綁定本人及搜尋工作階段。套用 NAS AGENTS.md 和主題索引。 |
| 教會後台 | admin 可查詢、預覽及執行既有業務操作。寫入使用原生 MCP elicitation，確認一次後重新核對角色、版本及內容。 |
| 共用 MCP | 依已發布的 Skill、啟用狀態及指定角色探索。個人 OAuth 使用本人連結。 |
| Windows 分檔 | admin 可查詢本人進度或提交確認的分檔工作。維持工作機主動領件契約。 |
| 個人 MCP | 探索本人的已登錄服務及 tools/list，依 schema 呼叫並回傳當次工具結果。 |

隔離驗收使用一次性 PostgreSQL 的 AI_TEST_DATABASE_URL 執行 `go test -race -count=1 ./...`。設定 NAS_TEST_PLAYWRIGHT 與 MCP_TEST_PLAYWRIGHT 指向本機 Playwright，另執行 `node hybrid.browser.test.js`、`node mcp.browser.test.js` 和 `node renewal.browser.test.js`。正式驗收須分開核對推論及 WebUI 的修訂、拒絕未授權存取與本人選項。合成測試不代表真實供應商相容性。

## NAS 受控寫入（分階段，預設停用）

正式站未開通 RW 時，兩種角色照舊使用 RO 搜尋及讀取 PDF、DOCX。首批 RW 只為全域 admin 提供固定核准子樹的 `nas_rw_read_text`、`nas_rw_write_text`、`nas_rw_status`、`nas_rw_restore`，每檔限 64 KiB UTF-8 的 TXT、Markdown。不新增介面或獨立使用者角色。DOCX／XLSX 的完整格式保留、結構化編輯差異和備份復原另以受控合成檔驗收，未開通前只讀既有支援類型。

- 由原生 HHC OIDC 取得當前 admin，拒絕一般同工、舊登入代理或 child principal。原生 MCP 表單呈現逐字的目前及新內容、建立或修改、路徑、大小、SHA-256。Server-side plan 綁定本人、SID、auth version、操作 ID、內容雜湊與兩分鐘期限，最多保留 16 份 NAS 待確認計畫。只能本人明確接受一次，執行前再驗權及比對實際版本。復原也須重新預覽及確認。
- 使用既有 `hhc_ai` PostgreSQL，以獨立 `nas_rw.sql`、`nas_rw_role.sql`、`nas_rw_table_grants.sql` 遷移及 `hhc_nas_rw` 專用帳號，只需目標表 SELECT、`INSERT(id,actor,state,sealed)`、`UPDATE(state,outcome,updated_at)`。原檔位元組、路徑及前後版本使用獨立 256-bit AES-GCM 金鑰加密，金鑰需能解密保存期限內的舊備份。交易先提交 before-image 與 `unknown` 紀錄，再發送一次中繼操作。相同 ID 不再派送，即使已斷線或狀態結算失敗。操作收據查詢不回傳原檔。備份保留期限及復原授權須在正式啟用前確認。
- 既有主 Bastion 的獨立 `nas-write.internal:15445` 固定端點只接受 TLS 1.3 mTLS 及兩個 JSON POST（`/v1/inspect`、`/v1/apply`）。每次請求由專用 account mount 交付固定 RW 密碼，Bastion 不持久儲存。只經 Tailscale TCP 445 到固定 NAS，強制 SMB 3.1.1 加密。新增採 CREATE_NEW；既有檔以獨占原物件 handle 核對 parent ID、file ID、change token、大小及 SHA-256，原位寫入、截斷、flush、回讀；拒跨界、DFS、reparse、非預期掛載或別名。確定未寫入才回報 `conflict`，完全符合回讀才回報 `verified`。其餘為 `unknown`。無刪除、改名、取代或自動重送。
- 失聯後以 `nas_rw_status` 查未知收據，重新核對最新現況。已確認的復原需其精確讀回版本仍在，未知結果須重新取得當前資料、顯示目前與備份完整差異，另由本人確認。復原以新操作 ID 保存當前 before-image，執行前再次鎖定比對；新檔半成品不能由 AI 刪除。實機驗收須確認兩類刪除權、並行鎖、實體路徑和中斷恢復。

正式啟用需另行核准以下獨立、精確預覽，不能因合併程式自動啟用。

1. `hhc_ai` 先由 DB／ledger schema 管理身分套用 `nas_rw_role.sql`（`hhc_nas_rw` 新 role 初始 NOLOGIN、限兩連線，DB-specific search_path 固定 ledger）；再由既有 ledger migration 身分在一次交易套用 `nas_rw.sql` 與 `nas_rw_table_grants.sql`。核對 `nasRWDatabaseReady` 欄位級權限及其他服務表拒絕。另經核准的安全憑證交付才設定新密碼並允許登入。獨立保管連線和備份金鑰，不覆蓋既有帳本或 MCP 資料庫認證。
2. NAS 專用 Key Vault 的新 RW 身分只讀六個固定版本（既有 RW 密碼、獨立 server CA/client cert/client key、資料庫連線與備份金鑰）。受保護 account 部署專用身分，`identitySettings.lifecycle=None` 且只掛 account。掛載 `/run/secrets/nas-rw/{server-ca.pem,client.pem,client.key,password}`；設定 `NAS_SERVICE_RW_ENABLED=true`、`NAS_SERVICE_RW_SCOPE`（十二個 RO 核准根目錄下的隔離子樹）、`NAS_SERVICE_RW_RELAY_IP`（主 Bastion 私網 IPv4）、`HHC_NAS_RW_DATABASE_URL`（hhc_nas_rw、hhc_ai、sslmode=verify-full）、`HHC_NAS_RW_DATA_KEY`（獨立 Base64 32-byte AES key）。未設定或 false 時工具不登錄，部分設定、過寬資料庫角色或憑證無效時拒絕啟用。
3. 固定 Bastion 私網 listener/mTLS、Tailscale Grant 僅主 Bastion 至 NAS 的 TCP 445、只對 RW SA 允許 DSM SMB，先在隔離子樹核對 ACL；保留現行 RO 及 TCP5000 機制。改動前核對二段網路、身分、TLS 與版本綁定，先用合成檔驗收建立、原位修改、下游拒刪／改名、衝突、斷線復原、撤權和普通同工無 RW 工具，以及無資料外流。確定正式目錄有效權限後另審擴大範圍。回復先停 RW 入口，確認待處理收據與保留備份，再撤身分、SMB及網路授權。

離線 `go test -race -count=1 -run '^TestNASRW|^TestNativeNASRW' .` 搭配一次性 PostgreSQL、fixture HHC OIDC 及 mTLS 合成中繼，驗證權限、原生表單、加密備份、重播、版本衝突、撤權、部分寫入及 DB 中斷。測試無正式 NAS、SMB ACL 或正式資料庫連線。

## 原 Telegram `weekly-reader` 已發布週報查詢

沿用 Laptop-audio 原始 `weekly-reader/SKILL.md`（SHA-256 `9d3c10fc4517d5d2b9a404d7cf366c20e61d5b355e9c04c5f21b6ad1af54905b`）。原 Skill 透過 `church_weekly` 查目前正式資料，來源期數、PDF 頁碼、引文和 `candidate`／`verified` 狀態一起回傳。原文可直接匯入 Open WebUI 原生 Skills；查詢工具名稱為 `church_weekly_query`。user 與 admin 都由 HHC 原生 OIDC 授權，無需舊 Telegram 登入；抽取、發布、校訂、legacy sayings 索引等功能未接入這個查詢。

在原資料擁有者核准的環境中，以 [weekly_snapshot.py](documents/weekly_snapshot.py) 匯出。它執行原 `issues JOIN current_issues` 的 SQL，唯讀、單一一致交易選出每期目前發布版本；尚未發布、被取代的版本、草稿、原始 PDF 內容、舊權限資料和個人工作區不在匯出範圍。原始來源的 PDF 檔名、SHA-256 和頁數保留，來源機器的完整路徑或 URL 已截除。已發布的 payload 及其原發布證據保留，匯出本身不重新讀取 PDF。無效頁碼、狀態或不完整指標會停止，不覆蓋上次有效快照。

```powershell
python -B weekly_snapshot.py --database <existing-original-db> --output <approved-export-dir>\published.json
```

正式交付建議由原 Windows publisher 在已確認的正式發布交易之後，使用原 Windows 帳號既有的 NAS 寫入許可，將單一 `published.json` 原子替換到文字事工內核准的專屬資料夾（待核准的例子 `/文字事工/AI週報索引/published.json`）。同目錄暫存檔寫完並 fsync 後才替換，匯出失敗保留先前資料。已核對舊 Gateway 手動發布、更正與排程都呼叫 `Weekly.publish()`；[publisher hook 交付與預覽](worker/README.md#原-weekly-publisher-的已發布資料匯出) 保留三個成功 commit 的回傳語意，包含冪等重送。未提交的資料不得匯出。實際 Windows 到 NAS 的替換及讀取隔離須用合成檔驗收。

讀端沿用既有 Bastion 15444 mTLS 及 `svc-hhc-ai-ro` 登入，每次查詢只讀這個部署指定檔案；前後比對檔案路徑、真實位置、大小、修改時間及非掛載物件。主 Bastion 必須先接受相同固定檔案的 path SHA-256 設定及限定 `getinfo`／`download`；現有 NAS 一般搜尋、PDF/DOCX 選擇不開放 JSON。AI API MCP 端的隔離 Python 子程序只接收此次查詢的檔案 bytes，檢查格式後回傳該期紀錄，不掛載 NAS、不保留來源檔或持有憑證。若路徑被更換或下載途中 metadata 不符就停止，不自動重試。

獨立發布預覽需確認來源出刊目錄、publisher 權限、僅唯讀 SA 可讀取、非共享連結或掛載的實際中繼路徑，以及 account 與 Bastion 完全相同的核准路徑。`HHC_WEEKLY_READ_ENABLED=true` 及 `HHC_WEEKLY_NAS_PATH` 只在原生 OIDC account 容器一併設定，回復時同時移除。先核對持久資料交付和既有中繼，再用 `native-official-weekly` 預覽必要的 account 固定映像與兩項設定（舊三容器版本另含文件映像），驗收後更新映像基準。`native-official-weekly-rollback` 移除兩項開關並保留當前映像與其他原生工具。無有效來源時維持停用，無需新的資料庫、Blob 容器或服務容器。

查詢僅接受 `{"issue":"latest"}` 或 `{"issue":"1753"}` 一個固定參數。回傳快照時間及該期目前版本，無紀錄時 `record:null`；latest 指該份快照內的最新資料，不能當成網站即時發布狀態。每次查詢前後重新查驗本人 HHC 授權，不把帳號、Token 或角色傳給文件容器。合成測試涵蓋原 SQLite WAL 交易、舊版及草稿隔離、更新失敗保留前版、兩角色、跨角色錯誤輸入、期間撤權、來源和狀態、缺少或損毀的快照及 Linux 離線唯讀 worker。未讀取真實週報資料、未建立正式快照。

## 其他原 Gateway Skills 的接續條件

- `split-sunday-video-to-mp3` 現行 Windows Worker 已能領受 HHC admin 確認的 `sourceId`，直接執行原 `media_pipeline.py export`／`validate`，需先在本機用原分檔流程產生已批准的 manifest，再 `worker.py prepare`。原 Skill 的錄影選擇、ASR 切點、分配表、輪值快照及正式套件發布仍由原安裝流程負責；將這些前後步驟納入 ai-chat 時，沿用既有派工識別碼和原始工具，實測原生 Windows 的兩個工作區及中斷恢復。分檔完成不等於輪值已登記或 OneDrive 已發布。
- `weekly-report-draft` 沿用本機分檔與 `transcribe-weekly-report` 的文字審查及 Word 工具，原始 Skill 的 Gemini 暫時對話需取得發起人專用瀏覽器的本人登入授權與 HHC 身分對應。共用 Google Drive 的唯讀 OAuth 不授予 Gemini 網頁登入或上傳 MP3。正式 OneDrive 套件發布仍需原 `publish_bundle.py` 的 hash、輪值及收據查驗。原 Skill 的去識別設定待逐一補上已核准來源。
- `church-lyrics-ppt` 原 `scripts/build_lyrics.py` 可在 Linux 執行，不依賴 Windows Office；固定原版範本、合法標楷體字型及逐頁渲染驗收仍需要實際交付。沿用 AI API MCP 端的文件子程序產檔，復用 #33 已測的同名衝突、短效確認、來源雜湊與不確定結果邏輯，但現行 OneDrive 使用本人 `Files.Read`，`Files.ReadWrite` 對目標的委派同意需另行交付，原連結及範圍維持。文件容器僅產檔，既有 OAuth broker 持本人憑證並固定已核准雲端資料夾；建立組織檢視分享連結、更新既有檔案及 eTag 比對應依原 Skill 另驗收。

## 身分與協定

使用專用唯讀服務憑證。服務只可在驗證該憑證和來源後採信下表，並依其政策再次驗權。瀏覽器及模型均不可指定這些欄位。

| HTTP 標頭 | 用途 |
|---|---|
| X-HHC-MCP-Actor | 依登入帳號與登錄代碼分域的不可讀識別碼，不含信箱，作為私人工作區的所有者 |
| X-HHC-MCP-Role | 現行 HHC 角色 user 或 admin |
| X-HHC-MCP-Request | 單次操作識別碼，同次連線的初始化、列舉、調用和關閉共用。去重鍵包含工具及操作類型 |

確認綁定本人、登入工作階段、角色、登錄內容、Skill 版本及參數。每個登入工作階段只保留最新的確認，兩分鐘內限用一次。確認、實際調用及回傳前重新驗權。拒絕轉址、自動重試及跨服務傳遞登入資料。單次查詢最多 85 秒，單次 HTTP 最多 75 秒，只顯示一段最長 8192 位元組的文字。逾時、斷線和回覆無效均不得當成成功。服務稽核只記代碼、操作者代碼、時間、工具、結果分類與耗時，不保存問題、回覆、參數實值、憑證或完整標頭。

## 教會設備對接

規劃中的唯讀工具為 projector_get_status。輸入為 target 別名，例如 left。私有清冊負責硬體位址和型號，未核實的 center 不登錄。回傳一段文字，包含設備別名、實測時間、電源狀態或無法確認原因。位址衝突、設備身分不符、離線、過期或拒絕連線均回 unknown。不得推測關機。預設 user 與 admin 可查，現有影音分檔維持 admin。Skill 指引用詞和查詢步驟，無開關機權限。

工作機主動領件，無查詢時不接觸設備。服務若能在期限內完成，維持同步並於逾時取消尚未領取的工作。長任務另採以下契約，首版客戶端未實作非同步查詢，不能先啟用長任務。

- 待領取 → 執行中 → 完成、失敗、取消、到期或結果未知。提交時鎖定 Actor、工具、工作區、請求 ID、範圍及絕對期限。排程以唯一鍵去重，逾期不交付。
- 查狀態、領件、取消及讀結果時重驗現行授權與同一所有者。取消待領件即作廢，已執行須由工作機證實，不能用前端關閉推論取消。結果未知禁止補送。工作機只接受固定查詢與別名，無任意 shell。
- 測試同一請求重播、兩人互查、撤權、逾時、取消與斷線補報。未驗收前不登錄。未來控制另審，須全域管理員本人預覽及短效二次確認、現場在線立即執行與回讀，不允許離線補送。

### HHC-Drive 投影機 MCP（預設停用）

首批只支援經實機驗收的兩台 Epson，公開工具入參限 `left`／`center`。提供 `projector_get_status`、`projector_power_on`、`projector_power_off`、`projector_set_input` 與 `projector_set_mute`。兩台僅支援影音同時遮蔽與恢復，單獨畫面或聲音 mute 不開放。訊源須由設備當次回報清單取得。開關機、訊源、mute 均向硬體讀回狀態；逾時或不符回報 unknown，不能自動重送。

`cmd/projector-mcp` 為 HHC-Drive 的原生 Linux 程式，需在 NAS 驗證後由受控流程安裝；僅監聽配置中的 Tailscale 位址及高位連接埠，TLS 1.3，固定 `/mcp`。兩組呼叫服務各使用獨立 read/control bearer 憑證。read 不得探索或呼叫控制工具。私有設備清冊含核准 IP、硬體位址、型號，禁止提交真值。控制前重新確認硬體身分、型號與可用狀態，單一目標不並行，控制請求使用唯一 UUID、短效絕對期限與已確認狀態；設備鎖內重新查詢與比對，十分鐘內重播拒絕。呼叫者不可提供任意位址或 PJLink 指令。Bastion 只做私網傳輸，不需要 Windows Worker。

Open WebUI 的 native HHC MCP 沿用既有受保護 catalog 掛載及 config-only 發布。舊陣列格式仍可用；新版物件 `Tools` 保留原工具陣列，`Projectors` 選填 `Endpoint`、`ReadToken`、`ControlToken`、`CA`，缺少 Projectors 時停用。這些欄位不對模型、瀏覽器或共用 Skill 開放。用戶端驗證指定私有 CA，不跟隨轉址。原生使用者可查詢，僅全域 admin 主工作階段可控制；原生表單本人確認、相同參數與目前設備狀態重新核對後才調用。LINE 授權與既有 Harness 管理界線另行接入。

合成驗證 `go test -race ./internal/projector`。上版必須先核對 NAS 的原生程式、既有 Bastion 至 HHC-Drive 專用 TLS 路徑、兩個服務憑證、獨立讀寫授權、操作收據以及實際設備狀態。不得啟用公開路由或以管理 SSH 憑證作執行端。

## 離線驗收

以 AI_TEST_DATABASE_URL 指向可拋棄的 PostgreSQL，執行 `go test -race -run TestMCP .`。測試以本機 TLS 和官方 Go SDK 伺服器驗證不同端點、角色、版本、重送和無效選項。設定 MCP_TEST_PLAYWRIGHT 為本機 Playwright 套件絕對路徑後執行 `node mcp.browser.test.js`，只用瀏覽器合成回應。

## 個人 OAuth 唯讀查詢（隔離驗收）

Google Drive 是第一個個人 OAuth 來源。沿用相同目錄、共用 Skill、角色與本人二次確認機制。身分憑證保留在登入代理，不將 HHC 身分標頭傳送給外部供應商。首批只顯示檔案名稱或設計標題，每次最多十筆。尚未掛載正式設定。

- 建立多人使用的 Google Web OAuth 用戶端並啟用 Drive API。以 AI 入口加上 `/hhc/connections/callback` 作為唯一回呼。不要沿用 Account 的登入用戶端。
- 目錄保留 ID、Label、Role、Skill。Tool 固定為 `search_files`，OAuth 物件包含 Provider（drive）及 ClientID。禁止內嵌 ClientSecret，必須從同目錄的 google-client-secret 或 onedrive-client-secret 單獨掛載。Canva 的 canva-client-secret 尚未納入首批掛載。OAuth 不得設定 Endpoint、Token、Auth 或 Choices。整份目錄由受保護的服務端掛載，禁止提交到 Git。未配置時保持關閉。
- 同工在「我的連結」選擇該項目，點「連結 Google Drive」，前往 Google 授權，再回原分頁更新狀態。每次連結以五分鐘一次性 state 與 PKCE 綁定當前 AI 工作階段及工具設定。僅接受 `drive.metadata.readonly`。未取得 refresh token 則拒絕建立連結。
- 個人授權綁定 HHC 帳號、供應商、租戶、OAuth 用戶端與 scope。登出終止 AI 工作階段，同一人重新登入且仍有權限時可沿用連結。管理員也不能代用。使用前自動續期，同一人並行請求在資料列上序列化。供應商回覆 invalid_grant 時清除連結，暫時故障保留原授權且不重送操作。「解除連結」即清除此帳號在所有裝置上的本地授權，未完成的回呼和舊確認同步失效。Google 端撤銷另由本人管理。
- 正式啟用前須獨立預覽並核准資料庫、密鑰和掛載。由遷移身分在 hhc_ai 執行 mcp_links.sql，僅授予 hhc_mcp_links 對 ai_mcp_connection 的 SELECT、INSERT、UPDATE 及 ai_mcp_registry 的 SELECT、UPDATE。後者只記錄啟用項目的指紋、角色、版本、最後異動時間及操作者代碼。登入代理單獨掛入 HHC_MCP_DATABASE_URL（postgresql、sslmode=verify-full）和 HHC_MCP_DATA_KEY（Key Vault 的獨立隨機 32 bytes，標準 Base64）。授權資料以 AES-256-GCM 加密並綁定所有者及連結版本。部署不自動建表。更換資料金鑰前須另行規劃重加密和索引搬移，直接更換會使舊連結失效。停用時移除目錄與專用掛載。
- [Google 遠端 MCP 公告範圍](https://drivemcp.googleapis.com/.well-known/oauth-protected-resource/mcp/v1self) 缺少 drive.metadata.readonly，故使用與 OneDrive 相同的程序內 MCP，只呼叫 [Drive files.list](https://developers.google.com/workspace/drive/api/reference/rest/v3/files/list)。指定 files(name)、排除垃圾桶、最多十筆，僅顯示檔名。不讓模型組查詢式，工具結果只傳當次對話的模型。更換連結、切換工作階段、改參數、撤權或重送均不得沿用舊確認。
- 隔離驗收須將 AI_TEST_DATABASE_URL 指向可拋棄的 PostgreSQL，再以 `go test -race -run 'TestCloudOffline|TestOneDriveMCP|TestCanvaMCP|TestDurableMCPGrant|TestDriveMetadataOnly|TestPersonalMCPIsolation|TestMCP' .` 和 `node mcp.browser.test.js` 執行。真實驗收需另核對 Google 專案與同意畫面、組織政策、實際工具清單與回傳格式，先限測試帳號與無敏感性的檔名。沒有登入代理專用的正式掛載、發布預覽與回復證據前不得開通。

### OneDrive 與 Canva

所有來源共用上述查詢入口、持久授權和一次性確認。每個服務各自註冊一個 Web OAuth 用戶端，分別使用 AI 入口下的固定回呼。跨供應商回呼一律拒絕。服務端限定工具、目的地和權限，不接受聊天或模型提供的網址、路徑、租戶或權杖。共用 Skill 和角色仍從既有目錄設定。

| OAuth.Provider | Tool | 回呼 | 授權範圍 |
|---|---|---|---|
| drive | search_files | /hhc/connections/callback | drive.metadata.readonly 和離線存取 |
| onedrive | onedrive_search_names | /hhc/connections/onedrive/callback | 單一教會租戶的 Files.Read 委派權限與 offline_access |
| canva | search-designs | /hhc/connections/canva/callback | design:meta:read |

- OneDrive 須額外設定 OAuth.Tenant，使用 Entra 租戶與用戶端的 GUID。其他供應商不填此欄。採用同一程序內的 MCP 工具與記憶體傳輸，每次只有當事人的短效憑證。工具只向 [Microsoft Graph 個人雲端硬碟搜尋](https://learn.microsoft.com/en-us/graph/api/driveitem-search) 送出 GET，指定只選 name。Graph 可能以檔案內容比對關鍵字。委派 Files.Read 本身可讀文件，應用僅取名稱。未開放下載、上傳、全租戶權限或 Work IQ 通用問答。
- Canva 需建立 [Canva MCP 用戶端](https://www.canva.dev/docs/apps/mcp/access/)，使用其 [MCP OAuth 中繼資料](https://www.canva.com/.well-known/oauth-authorization-server)。只調用 [search-designs](https://www.canva.dev/docs/apps/mcp/tools/search-designs/)，不轉送連結、預覽、文字或續頁代碼。僅權杖端點接受用戶端驗證。
- 上線前逐個核對實際回傳 scope、refresh token、撤銷及再次登入。遠端工具如沒有唯讀標記或要求更廣權限，就停止驗收。不得以共用帳號或舊服務憑證代替。未實測前保持未登錄。

## 我的 MCP（個人遠端工具）

同工和全域管理員在左側教會設定與服務中均可新增本人使用的公網 HTTPS Streamable HTTP MCP 服務。直接選擇無認證、Bearer、X-API-Key 或 OAuth。OAuth 先探索資源及發行者中繼資料，支援服務端動態註冊或依畫面提供的回呼網址自行登錄 Client ID/Secret。回呼依發行者區分，驗證 PKCE、一次性 state、登入工作階段、本人及設定版本；要求並加密保存 refresh token。使用時自動續期，遠端撤權需重新連結。金鑰類認證須由本人更新，移除即可清除本地設定和憑證。供應商授權可另在供應商端撤銷。

- 使用原 ai_mcp_connection 表的獨立每人 HMAC 擁有者代碼與 AES-GCM 密文，不增加資料庫權限或遷移。設定、工具和權杖一起加密，其他同工與管理員均無跨帳號查詢入口。更新採版本及密文比較，續期在同一資料列鎖定並保存旋轉後的 refresh token。
- 個人登錄不改動正式共用 MCP 目錄。探索使用 tools/list，最多 5 頁、256 個候選；每次保留最多 32 個相容工具，並可輸入關鍵字篩選後重新探索。每人最多 8 個服務、合計 64 個已探索工具且須符合加密記錄大小限制。使用 JSON Schema 實際驗證參數，拒絕遠端及無界 schema 引用、重複欄位與不精確數值。使用 bounded text/structured JSON 回覆。
- 本人連結後，原生 MCP 工具清單依該帳號動態探索。模型依工具 schema 呼叫，不取得登入憑證、端點設定或他人授權；成功結果會回到當次對話。請只登錄可信任的服務，遠端工具所宣告的唯讀資訊不能保證實際行為。
- 網路只允許公網 HTTPS 標準連接埠，實際 DNS 回應逐筆驗證、鎖定 IP 連線，拒絕非公網及特殊用途位址、教會與 Azure 管理網域、重新導向及環境 Proxy。每個請求只送該服務憑證，拒絕任意身分標頭、伺服器發起的互動或本機工具。每次調用重新核對登錄版本與工具 schema；不自動重送操作。發出後才撤權無法收回遠端行為，禁止回傳已撤權的結果。
- 新的相容服務可由本人直接設定，無須改程式或 PR。此版本不執行 stdio、任意 shell、內網個人 MCP、特殊認證協定、二進位或異步操作。供應商未提供相容 metadata、refresh token、DCR 或已登錄 Client ID 時，OAuth 可能須先在供應商端完成註冊；實際供應商相容性逐項驗收。

## 官方 Open WebUI 模式的共用登錄

原生 MCP 登錄從既有受保護 catalog 取得已核准的相容工具。全域管理員可在聊天使用 `hhc_mcp_catalog` 查看登錄、角色與開通狀態，並用 `hhc_mcp_configure` 經本人確認後啟用或停用。一般同工使用 `hhc_cloud_connections` 查看本人可用的雲端工具，透過 `hhc_cloud_connection` 開啟供應商授權頁或解除本人連結。供應商權杖仍保存在原有加密連結表。

原生模式新登錄的 Skill 欄位可省略。已發布的 Open WebUI Skills 保持原有用途，適合描述工作流程或選擇工具。既有 Google Drive 及 OneDrive 目錄項與授權識別碼應原樣沿用。新供應商只須有核准的 catalog 設定、對應憑證及管理員開通，已支援的認證與工具契約無須改程式。

啟用 OAuth 工具只表示平台允許本人授權。實際供應商驗收須由各使用者完成，包含首次登入、檔名或標題探索、原生聊天跨回合使用、重新登入、逾期續期和解除授權。對於 Canva，首批使用官方 `https://api.canva.com/connect/v1/mcp`、`design:meta:read` 和 `search-designs`，以實際 OAuth scope、唯讀工具註記與結果驗證為準。

## 原生 PDF 校樣與單次交付

[原生文字 Skill](printing/SKILL.md) 經審核後另行匯入。預設不登錄列印工具，不更動官方前端。先支援現有 NAS 唯讀 PDF。一般使用者和全域管理員均能選擇黑白或彩色，工作綁定本人。原生附件與 AI 成品尚未接入，不能用路徑或 URL 代替檔案權限。

- 校樣由 account 的 WEBUI_MCP_PRINT_PREVIEW=true 啟用。hhc_print_preview 要求 search_id、handle、color、fold。共用 NAS 容量與文件轉換器。瀏覽器表單顯示文件、預期頁序、選項和摘要，確認後重讀來源再核對雜湊。這是文字校樣，未做實機色彩或機械驗收。
- Windows Worker 使用 a3 橫向單面與 a3_short 橫向短邊雙面。原頁序、原始 PDF 校樣上限 80 頁。實際交付限 1–12 頁、一份，保留 3 號盤、薄紙、不折、不裝訂、不打孔。原生本人確認後僅在 [Worker 約定](worker/README.md) 的 profile 和原授權期限內取件。每個工作號只執行一次，未知結果保留阻擋，完成後本人可另確認新工作。
- Windows 與 Linux 路徑互斥。都未配置時不提供 hhc_print_submit 或 hhc_print_status。Linux 僅在完成指定設備實測、專用 mTLS 和固定轉換器驗收後，才可另行配置 PRINT_RELAY_IP、PRINT_C_PROFILE 及專用憑證。Linux 送印只接受 color + set，一份，不提供裝訂或自訂設備。確認前可取消，兩分鐘到期。沒有背景等待佇列。
- [中繼](printing/relay.py) 只接固定 PDF 請求。專用身分、目的地及固定紙盤的轉換器均由主機提供。需預先安裝已驗收的離線 render_c.py 與核准的固定紙盤設定，未提供時不能啟動。不得直接使用一般 PDF 解譯器作為轉換器。先持久記錄 unknown 再嘗試一次，重播只讀原收據。sent 不代表出紙。維護與回復保留私有帳本。禁止自動重送。
