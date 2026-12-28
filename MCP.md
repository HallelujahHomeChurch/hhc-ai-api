# ai-chat 工具契約 v1

## 分工

使用者從聊天欄輸入 `/mcp 想查的項目` 或點「同工工具 → 唯讀工具」，選擇已登錄的查詢。確認預覽前，系統僅向共用模型送出這次問題、核准選項、全域規則和對應的共用 Skill。遠端別名查詢的預覽會使用一次 Luna 額度。個人雲端工具直接預覽關鍵字，不使用模型。模型只能回傳一個選項序號。使用者看到實際工具、別名參數後按確認，伺服器才連線。回傳結果用純文字顯示收到時間，不回送模型、不寫聊天歷史，也不代表下次查詢的即時值。

- AI API 處理模型選擇、供應商認證、額度、計費、用量及既有資料責任。推論身分不持有 MCP 認證，也不存取登入代理的兩張 MCP 表。LINE 和 CMS 繼續用自己的服務身分。
- WebUI 保留私人聊天及 Skills。account 代理作為 MCP client，負責驗權、套用 Skill、預覽、確認和結果隔離。禁止從聊天傳入伺服器、廣域權杖、任意工具名或自由格式指令。Open WebUI 的原生管理介面、任意工具及直接連線維持停用。
- 服務擁有者提供遠端 [Streamable HTTP](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports) 和 [tools/list 及 tools/call](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)。認證、私有清冊、執行、重播防護和業務稽核由服務負責。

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

4. 全域管理員在「同工工具 → MCP 管理」選取已核准的網址、認證設定檔及工具。測試探索只檢查共用 Skill 和遠端工具清單。個人 OAuth 只檢查設定檔，不會替同工授權。指定開放對象並確認後才生效。管理員可將 user 收緊為 admin，不能放寬原本只限 admin 的工具。
5. 所有工具預設停用。啟用時再次檢查，停用不依賴遠端可用。切換時以資料庫版本拒絕舊頁覆蓋，每次變更會作廢所有待確認的查詢及尚未完成的 OAuth 回呼。已發出的請求無法收回，回傳時再次驗權。停用保留個人連結，原持有人在設定檔仍存在時可從「我的連結」解除。移除設定檔前應先處理既有連結。
6. 管理介面只接受目錄的 ID 和角色，不能貼入任意網址、密鑰或指令。新增目的地、輸入選項或認證需換受保護的目錄版本。只有共用 Skill 的發布、既有項目的啟停及收緊或恢復角色可完全在網頁完成。私人 Skill 只能整理提示內容。

## Ezra 的混合工具調度

1. 瀏覽器以同源 POST `/hhc/dispatch` 只提交 question。account 查核 HHC 帳號、分頁與角色，以目前使用者身分讀取 Skill 清單。只選取啟用、有版本且使用保留 ID 和名稱的共用 Skill。一般同工的候選清單不含任何後台操作。
2. account 以原有 WebUI 憑證和用量代碼呼叫私有 POST `/priv/v1/webui/dispatch`。共用模型收到全域規則、需求、可用動作名稱及共用技能說明，不含目錄設定、檔案、私人技能、OAuth 令牌或 HHC 身分。只允許 Luna、非串流、最多 512 輸出 tokens。用量及上游額度用盡時的切換沿用聊天規則。
3. 推論端只提供固定的 select_action 函式，拒絕呼叫者提供工具定義。僅接受一次函式回覆，參數為清單序號 choice 與查詢片段 query。0 代表無法判斷。負值、越界、非原文片段或多個呼叫均不能驅動工具。
4. account 重新驗權並查核對應技能或工具。選到純文字 Skill 才讀取當前版本的內容並生成文字，前後版本或權限改變則停止。選到工具時由本人確認前往，再走原處理流程。回覆只顯示於面板。未啟用自主連續執行、背景派工或跨工具傳輸文件。

| 工具 | 介面 | 隔離方式 |
|---|---|---|
| NAS | 唯讀服務的 search 和 read 在程序內透過 MCP 呼叫 nas_search 和 nas_read。個人 DSM 模式維持原路徑。 | user、admin 選定 12 個核准目錄之一。伺服器綁定會話、根目錄和本人分頁。只允許查詢字詞或單次檔案代碼。讀取後需本人再確認才送模型。 |
| 教會後台 | 內建 tools、choices、preview、confirm | 全域 admin 才能看到入口。載入表單前再次列舉可用項目。模型沒有確認票據，不能跳過預覽或執行寫入。 |
| 已登錄 MCP | 從管理目錄中選已啟用且符合角色的項目 | 重新核對目錄與 Skill，開啟後以指定 ID 檢查工具。個人 OAuth 限本人連結。 |
| Windows 分檔 | 保留原派工入口，未接入本批調度 | 限 admin，未新增 shell、檔案路徑、投影機或列印。 |

隔離驗收使用一次性 PostgreSQL 的 AI_TEST_DATABASE_URL 執行 `go test -race -count=1 ./...`。設定 NAS_TEST_PLAYWRIGHT 與 MCP_TEST_PLAYWRIGHT 指向本機 Playwright，另執行 `node hybrid.browser.test.js`、`node mcp.browser.test.js` 和 `node renewal.browser.test.js`。正式驗收須分開核對推論及 WebUI 的修訂、拒絕未授權存取與本人選項。合成測試不代表真實供應商相容性。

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

## 離線驗收

以 AI_TEST_DATABASE_URL 指向可拋棄的 PostgreSQL，執行 `go test -race -run TestMCP .`。測試以本機 TLS 和官方 Go SDK 伺服器驗證不同端點、角色、版本、重送和無效選項。設定 MCP_TEST_PLAYWRIGHT 為本機 Playwright 套件絕對路徑後執行 `node mcp.browser.test.js`，只用瀏覽器合成回應。

## 個人 OAuth 唯讀查詢（隔離驗收）

Google Drive 是第一個個人 OAuth 來源。沿用相同目錄、共用 Skill、角色與本人二次確認機制。身分憑證保留在登入代理，不將 HHC 身分標頭傳送給外部供應商。首批只顯示檔案名稱或設計標題，每次最多十筆。尚未掛載正式設定。

- 建立多人使用的 Google Web OAuth 用戶端並啟用 Drive API。以 AI 入口加上 `/hhc/connections/callback` 作為唯一回呼。不要沿用 Account 的登入用戶端。
- 目錄保留 ID、Label、Role、Skill。Tool 固定為 `search_files`，OAuth 物件包含 Provider（drive）及 ClientID。禁止內嵌 ClientSecret，必須從同目錄的 google-client-secret 或 onedrive-client-secret 單獨掛載。Canva 的 canva-client-secret 尚未納入首批掛載。OAuth 不得設定 Endpoint、Token、Auth 或 Choices。整份目錄由受保護的服務端掛載，禁止提交到 Git。未配置時保持關閉。
- 同工在「我的連結」選擇該項目，點「連結 Google Drive」，前往 Google 授權，再回原分頁更新狀態。每次連結以五分鐘一次性 state 與 PKCE 綁定當前 AI 工作階段及工具設定。僅接受 `drive.metadata.readonly`。未取得 refresh token 則拒絕建立連結。
- 個人授權綁定 HHC 帳號、供應商、租戶、OAuth 用戶端與 scope。登出終止 AI 工作階段，同一人重新登入且仍有權限時可沿用連結。管理員也不能代用。使用前自動續期，同一人並行請求在資料列上序列化。供應商回覆 invalid_grant 時清除連結，暫時故障保留原授權且不重送操作。「解除連結」即清除此帳號在所有裝置上的本地授權，未完成的回呼和舊確認同步失效。Google 端撤銷另由本人管理。
- 正式啟用前須獨立預覽並核准資料庫、密鑰和掛載。由遷移身分在 hhc_ai 執行 mcp_links.sql，僅授予 hhc_mcp_links 對 ai_mcp_connection 的 SELECT、INSERT、UPDATE 及 ai_mcp_registry 的 SELECT、UPDATE。後者只記錄啟用項目的指紋、角色、版本、最後異動時間及操作者代碼。登入代理單獨掛入 HHC_MCP_DATABASE_URL（postgresql、sslmode=verify-full）和 HHC_MCP_DATA_KEY（Key Vault 的獨立隨機 32 bytes，標準 Base64）。授權資料以 AES-256-GCM 加密並綁定所有者及連結版本。部署不自動建表。更換資料金鑰前須另行規劃重加密和索引搬移，直接更換會使舊連結失效。停用時移除目錄與專用掛載。
- [Google 遠端 MCP 公告範圍](https://drivemcp.googleapis.com/.well-known/oauth-protected-resource/mcp/v1self) 缺少 drive.metadata.readonly，故使用與 OneDrive 相同的程序內 MCP，只呼叫 [Drive files.list](https://developers.google.com/workspace/drive/api/reference/rest/v3/files/list)。指定 files(name)、排除垃圾桶、最多十筆，僅顯示檔名。不讓模型組查詢式，不將檔名或結果傳給模型。更換連結、切換工作階段、改參數、撤權或重送均不得沿用舊確認。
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

同工和全域管理員在同工工具中均可新增本人使用的公網 HTTPS Streamable HTTP MCP 服務。直接選擇無認證、Bearer、X-API-Key 或 OAuth。OAuth 先探索資源及發行者中繼資料，支援服務端動態註冊或依畫面提供的回呼網址自行登錄 Client ID/Secret。回呼依發行者區分，驗證 PKCE、一次性 state、登入工作階段、本人及設定版本；要求並加密保存 refresh token。使用時自動續期，遠端撤權需重新連結。金鑰類認證須由本人更新，移除即可清除本地設定和憑證。供應商授權可另在供應商端撤銷。

- 使用原 ai_mcp_connection 表的獨立每人 HMAC 擁有者代碼與 AES-GCM 密文，不增加資料庫權限或遷移。設定、工具和權杖一起加密，其他同工與管理員均無跨帳號查詢入口。更新採版本及密文比較，續期在同一資料列鎖定並保存旋轉後的 refresh token。
- 個人登錄不改動正式共用 MCP 目錄。探索使用 tools/list，最多 5 頁、256 個候選；每次保留最多 32 個相容工具，並可輸入關鍵字篩選後重新探索。每人最多 8 個服務、合計 64 個已探索工具且須符合加密記錄大小限制。使用 JSON Schema 實際驗證參數，拒絕遠端及無界 schema 引用、重複欄位與不精確數值。使用 bounded text/structured JSON 回覆。
- 可直接選工具及填參數，或使用 /ezra。Ezra 將本人可用工具的名稱與描述及當次需求交給共用模型選擇一項，再以選中工具的 schema 產生建議參數。提示中不得放入秘密。模型不取得登入憑證、端點設定或其他帳號工具。本人可修改建議的 JSON，預覽時顯示目的地、工具及確切參數；每次呼叫須明確確認，有寫入／未知風險的工具均提示遠端可能變更或刪除資料。伺服器直接回傳純文字，結果不自動再送模型。請只登錄可信任的服務，MCP 遠端所宣告的唯讀資訊不能保證其真實行為。
- 網路只允許公網 HTTPS 標準連接埠，實際 DNS 回應逐筆驗證、鎖定 IP 連線，拒絕非公網及特殊用途位址、教會與 Azure 管理網域、重新導向及環境 Proxy。每個請求只送該服務憑證，拒絕任意身分標頭、伺服器發起的互動或本機工具。每次確認重新探索比對工具及 schema；不自動重送操作。發出後才撤權無法收回遠端行為，禁止回傳已撤權的結果。
- 新的相容服務可由本人直接設定，無須改程式或 PR。此版本不執行 stdio、任意 shell、內網個人 MCP、特殊認證協定、二進位或異步操作。供應商未提供相容 metadata、refresh token、DCR 或已登錄 Client ID 時，OAuth 可能須先在供應商端完成註冊；實際供應商相容性逐項驗收。
