# 私有服務部署契約

這裡只建置範本與驗證。禁止從開發分支部署。使用同一個受控 Container Apps 環境與私有資料庫網路。共用平台管理資源群組、資料庫、受控身分、網路、DNS 和逐筆祕密授權。發行流程審核不可變映像摘要、固定版本識別、模型、費率、成本上限與回復計畫。不得把實際祕密或參數檔加入版本控制。

1. 先準備獨立資料庫及 TLS 連線。main.bicep 預設只建立手動遷移工作，遷移身分只讀自己的資料庫連線。完成遷移及權限檢查後才允許 activate。推論 App 無外部入口，僅允許同環境 HTTPS。參數 routes 對應 README 的 AI_ROUTES_JSON。各工作分別設定路由和預算前，不接受該項請求。
2. 推論 App 直接使用 LINE 原有兩筆主金鑰與代理的固定版本參照。伺服端與每個消費者的用途憑證版本須一致。核對受控身分有權拉取映像、讀指定版本並呼叫核准的 Azure 帳戶，拒絕無關祕密。私有端點與 DNS 另外驗收。正式切換前以負面測試檢查跨用途及公網存取。
3. 使用同一環境的獨立 hhc-webui App，只有 8081 接收內部 HTTPS 轉送。Open WebUI v0.14.2 slim、本版登入代理及轉檔程序使用核准的 ACR 摘要。保留品牌。聊天在本機 8080，只有回環 8082 代理持有推論用途憑證。WebUI 使用獨立資料庫，禁止讀寫推論帳本。新環境先驗身份、連線數、遷移和資料保存政策。
4. 唯一對外入口是 Gateway 的 https://ai.alive.org.tw，核對憑證、DNS、固定路由標頭和內部目的地。入口先驗 HHC Account 才回傳 WebUI 頁面、靜態檔、模型列表或資料。拒絕公網私有路由、偽造身分標頭、WebSocket 升級及未授權輪詢。OAuth 回呼查詢字串不得出現在記錄中。
5. 核准並註冊 confidential OAuth 用戶端 hhc-webui，token_delivery 為 browser_cookie，唯一回呼 https://ai.alive.org.tw/hhc/callback。Account FE 精確允許此回呼。授權請求只帶 openid profile，完整 Agent 的用戶端 AllowedScopes 使用 [範圍清單](webui-scopes.txt)。入口以 Account 的 /me 確認全域 admin 角色或明授的 ai:webui:use。Account 僅為全域管理員產生供既有下游使用的 ai:webui:admin 相容範圍。該字串、萬用碼和 WebUI 本地角色皆不能單獨授予管理權。驗收同工與管理員的權杖差異。用戶端許可清單不會替任何人授權。
6. 先用 bootstrap，僅 HHC 全域管理員允許首次登入。入口只透過回環用固定的合成擁有者初始化四款聊天模型，給所有已通過入口的 WebUI 使用者這些模型的讀取權，隨即將擁有者降回 user。沒有任何同工會收到原生 admin 憑證。若初始化或降權失敗，拒絕登入並檢查本機帳號狀態。驗明一般使用者不能修改模型、工具或連線，確認乾淨 DB 與重新啟動後都可選擇模型。再切 staff 以納入 ai:webui:use。業務授權管理仍用既有後台。
7. 登入採一次性 state、PKCE S256、Secure HttpOnly Cookie，入口只在記憶體持有最長 15 分鐘的存取權杖，重啟後重新登入。不轉送帳號 Cookie。每個資料請求重驗 /me 與本機身分。初始模式只允許臨時文字對話，個人歷史及續期分別由下列階段啟用。停用原生上傳、連線管理、執行工具、網路搜尋與外部模型。驗收不同帳號切換、Socket.IO 短輪詢、登出、撤權、升降權、權限服務故障及舊分頁。共用設備使用獨立瀏覽器設定檔。
8. 驗收失敗時關閉 Gateway 入口並撤銷工作階段，保留資料庫，依上版流程回復最後驗收過的映像和設定。舊副本和工作排空後才撤回既有 LINE 與 CMS 的舊授權。

## 同工私人文件

省略 documents 時關閉文件功能。啟用時提供專用私網 Blob 帳戶、獨立金鑰版本及文件映像摘要。儲存體授權限專用 documents 容器。hhc-webui-document-key 使用獨立的 32 隨機位元組標準 Base64。金鑰輪替前停用上傳、排空及清除，避免舊資料無法解密。

文件處理與 WebUI 位於同一 App。轉檔子程序限制檔案、網路、記憶體與時間，沒有業務或推論憑證。平台身分在 App 層級共用，務必驗證所有映像及 Linux amd64 的 seccomp 行為。以 sh documents/smoke.sh 驗收回環及錯誤拒絕。私人檔案未掃毒，不應自動開啟。正式資產另走 CMS 和 Asset API 的標準程序。

每人 16 份，每份 8 MiB。24 小時到期拒讀，每 5 分鐘掃描清除到期物件，Blob 生命週期提供非同步備援。驗收跨人存取、撤權、重登、刪除、檔案修改及另存。禁止開啟歷程版本或備份導致非預期留存。單副本，換版先排空。

## 發行

PR CI 完整驗證三個映像及編譯範本後，封存七天。合併後發布只接受成功的完整 CI、完全相同的 main 原始碼樹與 GitHub 簽署的映像及範本 checksum 證明（精確來源 ref 與 commit）；封存逾期或來源不符時，先獨立在 main 執行 CI。先設定受保護的 ai-publication 環境及專屬 OIDC，限 main，僅允許讀取專用發布憑證。ACR scope map 只授予 hhc-ai-api、hhc-ai-documents、hhc-ai-webui 的內容讀寫，不授予刪除或共用登錄庫 AcrPush。憑證由管理者產生並保存在 Key Vault 的 hhc-ai-acr-publish，僅經標準輸入交給本次工作專用的 Docker 設定，工作結束立即清除。執行 Publish verified AI images；可選填該次成功 CI run ID，省略時自動核對來源。檢查 revision、SHA256SUMS、拉回的映像及 digest。此工作不建立部署身分、不授予 Azure 權限，也不自動修改正式 App。另須具備審查過的正式部署工作、參數、私網健康檢查與回復證據才可開通。禁止使用臨時本機部署替代。

### 首次建立私有工作負載

Bootstrap private AI 僅限首次建立。先驗證資料庫、網路、私有 DNS、映像、祕密版本和各身分的授權，再啟用僅允許 main 的 ai-bootstrap 環境。部署用 OIDC 與發布、執行身分分開。只授權 AI 資源群組必要的部署和工作負載操作、三個指定身分的指派及既有受控環境的加入。禁止使用發行者憑證部署。環境變數 AZURE_DEPLOY_CLIENT_ID、AZURE_TENANT_ID 和 AZURE_SUBSCRIPTION_ID 指向同一核准目標。

AI_VERSION_PINS 只放版本識別碼，使用 main.bicep 的 versions 欄位。AI_WEBUI_VERSION_PINS 使用 webui.bicep 的 versions 欄位，另加 document。chat 要和主範本的 webui 相同。AI_ROUTES_JSON 只放經核對的模型及費率。禁止放入任何祕密值。流程會用 Go 實際設定解析器配合合成憑證檢查路由，無法驗證供應商餘額或實際單價。

1. 指定當前 main 成功發布的 run ID。流程會檢查該次發行的提交、三個 ACR 摘要與已編譯範本。舊版缺少發行紀錄時需重新驗證與發布。
2. 各階段先讓 reviewed 留空。比對發行摘要、私網入口、核准參數、必要授權和唯一新增的資源。再以同一組輸入及該次預演的 SHA-256 執行。重新預演的結果須完全相同。任何失敗都先查實際狀態，已建立的資源不得用此流程覆寫或重跑。
3. migrate 只建立並執行一個手動工作。記下經驗證的執行名稱，查核結構及資料庫權限。inference 須帶入該名稱，流程比對唯一執行的映像、命令、受控身分及資料庫參照。完成後另驗私網健康及錯誤授權拒絕。
4. webui 僅開放 bootstrap。先核對 OAuth 回呼、文件金鑰及容器隔離。驗證新修訂健康之後再依前述步驟驗收首次同工登入、撤權及各來源功能。此流程不開通公網、不切換消費者、不變更既有版本。後續換版或復原另走經審查的發行流程。

### 聊天室登入元件修補

未掛載 NAS 時使用既有 Bootstrap private AI 的 webui-account 階段。已掛載的版本改走下方分階段流程。限同一份 main 的成功發布收據，原有三個映像須與前次驗證的正式版本一致。只更換 hhc-webui 的 account 容器映像，保留 chat 與 document-worker。先留空 reviewed，核對現行健康修訂版、來源和目的摘要後，使用相同收據與預覽 SHA256 重跑。完成後核對 100% 流量、未登入阻擋、登入及兩輪暫時聊天。

若新版就緒後驗收失敗，在同一 main 與收據有效期間，以 webui-rollback 重新預演及核准還原。若新版尚未就緒，流程會檢查原版是否仍健康且承接 100% 流量並停止，不覆蓋進行中的變更。主線更動或收據過期後，須另以經審查的修補 PR 重新建立發布證據。這兩階段不影響原有的首次建立流程。

## 聊天模型切換（限尚未掛載 NAS 的版本）

在 Azure 同款部署就緒後，用 `chat_routes.json` 核對 AI_ROUTES_JSON 的四個聊天項目及其餘工作路由均不變，保留所有其他用途。兩端均採長上下文費率保守估算，實際收費以供應商為準。變更費率須一起修改 Go 驗證及設定檔。由已通過主線驗證及發布的收據，先執行 chat-models，再執行 webui-account，每一步分別預演、審查摘要、套用及驗證。本次兩步分別僅更新推論及登入側車映像，必須保留既有的私人 Skills 權限。原有 hhc-chat 在過渡期間可繼續使用。

需要回復時先 webui-rollback，後 chat-rollback。兩者只回復映像，保留四款模型，不依賴已退役的舊部署。兩者皆重新審核預演，不需調整帳號、金鑰或網路。若只回復登入側車，既有授權仍須透過入口的模型檢查。

## NAS 轉送驗證

在經核准的 WebUI 工作負載中執行一次 `/hhc-ai-api nas-ready`。設定 NAS_RELAY_IP 為指定的私網 IPv4，將專用伺服器信任根 server-ca.pem、用戶端憑證鏈 client.pem 和 client.key 以唯讀檔案掛載在 /run/secrets/nas-relay。不要把金鑰放入映像、命令列或原始碼。只有持有這些掛載的工作負載可測試。

命令以 mTLS 驗證 nas-relay.internal，固定 TCP 15443 與 GET /ready，不使用環境代理或重導。限時八秒。結束碼 0 表示收到相容的 Auth v6 與 File Station List、Search、Download v2 探索結果。其他結果為非零，不輸出來源資料。失敗時依序核對掛載、憑證有效期與主機名、來源規則、轉送及上游版本。此命令不接受登入資訊，不連資料庫，不會自動執行，不改既有健康檢查。正式轉送、個人授權及檔案讀取須另驗。

### 隔離的 NAS 探測

受保護的 Bootstrap 工作流程選擇 `nas-probe`。先完成專屬身分、映像拉取、三個 Key Vault 項目與私網中繼審查。環境變數 `AI_NAS_RELAY_IP` 指定已核准的私網 IPv4，`AI_NAS_VERSION_PINS` 是以 server-ca、client-cert、client-key 為鍵的 JSON，每個值為 32 位小寫十六進位版本號。切勿填入憑證內容。

選取同一 main 的發布收據，留空 reviewed 先預覽。核對發布摘要、私網目標、版本和唯一新增的 Job 後，經核准才可帶入摘要重跑。只執行一次 nas-ready，無重試、無 DSM 登入、不更新 WebUI。成功只代表該次 API 探測通過。若已建立但失敗，保留執行狀態查明原因，禁止覆蓋既有 Job。Job 定義會保留，撤銷身分授權與移除定義須另行審查。

## 推論預算預覽

預設不設定 AI_BUDGET_JSON。既有供應商上限不變，無需新增帳本或祕密。設定格式見[預算說明](../README.md)。兩種作業都以編譯後的上限、實際路由及服務原有 Go 設定檢查為準。

- 新建環境僅 inference 階段讀取 ai-bootstrap 的 AI_BUDGET_JSON 變數。空值省略 budgetJson 參數與容器環境變數。非空值先通過 Go 預檢，再以原字串納入 what-if 和審核摘要，核對建立預覽與就緒版本的環境變數。原流程仍僅准建立，不能更新既有 App。
- 既有推論 App 使用離線預覽。從已核准 main 的乾淨 checkout 執行，先備妥該提交的受信任發布收據 receipt/ 及已驗證的 Go 相依。由受控環境提供 SUBSCRIPTION 和 BOOTSTRAP_BUDGET，將既有 App 的 ARM JSON 經標準輸入傳給 `python3 -B infra/budget_preview.py`。不輸入任何憑證，不將資源快照寫檔或輸出至日誌。只需 id、name、properties 的 latestRevisionName、latestReadyRevisionName、configuration（activeRevisionsMode 與 ingress）及 template（initContainers、containers 的 name、image、env，環境僅保留路由、兩個供應商上限與既有預算）。
- 先檢查收據來源、資源身分、流量與上限。腳本核對收據版本、環境欄位和新舊設定，輸出步驟與摘要，不呼叫 Azure，也不會部署。image-only 代表先保留原政策，另審映像升級並在完成後重做預覽。drain-before-policy 代表映像已相同，須核對月中帳務、峰值延遲、完整回復方案及實際變更差異，排空所有接單版本後才可另審單獨變更政策。unchanged 表示目標映像與設定已相同。摘要不可作為部署授權。禁止以空字串預覽移除上限。回復需先排空並套用先前核准的原始政策。

## 個人文件功能的發布與回復

本流程只操作 WebUI。先確認已驗收 N2 應用程式和中繼，使用獨立雙向 TLS 發行鏈，檢查 client CN、server SAN 與 CA，不可重用探測工作憑證。由具備讀取角色指派權限的維運者核對 hhc-ai-api-nas-files 僅具備三個 hhc-webui-nas-files-{server-ca,client-cert,client-key} 各自的 Key Vault Secrets User 權限，另驗三個版本可用。部署身分只能核對 UAMI 身分與版本參照，不能驗證憑證內容或盤點整個訂閱的角色。

1. 核對 main 發布收據及 account 的變更清單。在受保護的 ai-bootstrap 環境建立 secret AI_NAS_FILES_BINDING，JSON 包含 accountDigest（已核准 API 映像的 64 位小寫十六進位摘要）、clientId、principalId（專屬 UAMI 的兩個 UUID）、relay（私網 IPv4）、root（核准的 DSM 絕對路徑）及 versions（server-ca、client-cert、client-key 三個 32 位小寫十六進位版本）。不可放入憑證或 NAS 帳密。位址與路徑只交付給 account，會出現在 Azure 資源管理平面，勿公開輸出範本或原始回應。
2. 受保護 Bootstrap 選 nas-files，選本次 main 成功發布 run。先留空 reviewed。確認僅 account 換映像、增加 NAS_FILES_ENABLED、NAS_FILES_RELAY_IP、NAS_FILES_ROOT 與專屬掛載，既有 secret refs 及其他容器保持不變。新 UAMI 僅供平台解析 Key Vault，lifecycle 為 None。經核准後以同一組輸入和預覽摘要重新執行。流程於寫入前重讀版本、設定、身分和流量，ARM 沒有 ETag 時仍須避免其他操作者同時寫入。
3. 發布後核對新版本健康、流量與掛載，再由本人驗收。回復時保留原綁定及原本的 accountDigest，以當前 main 的發布收據選 nas-files-rollback，先預覽及核准才回到固定的舊 account 映像並移除新掛載與環境設定。驗證舊映像健康並承接 100% 流量後，再以 nas-files-cleanup 單獨預覽和核准移除專屬秘密參照與 UAMI，不刪除 Key Vault 或 Azure 身分。
4. 若更新中、候選版未接手、來源不符或清理遭歷史版本引用阻擋，流程停下。確認原服務流量、健康及 App 層設定後另行審查，禁止自動再次套用。復原前不要刪除版本、角色或綁定。

## WebUI 全域角色、同工聊天及 NAS 服務帳號唯讀發布

從已驗收的 N2 開始，保留原有 `AI_NAS_FILES_BINDING` 和其中的 accountDigest。以下各步使用同一份目前 main 的成功發布收據，期間固定 main 並留意收據只保留 14 天。每次在受保護的 `ai-bootstrap` 先留空 reviewed，核對來源、目標及該階段允許的差異，核准後再以該次預覽摘要套用。版本、設定、身分或流量不符即停。確認健康修訂版承接全部流量並完成該階段驗收後才繼續。流程不更新 chat、document-worker、推論服務或 Azure 角色。

1. `webui-global` 只更換 account 映像，維持 bootstrap。先驗收 Account 全域角色，再由全域管理員登入，確認四款模型初始化與降權、聊天及個人 NAS 功能。非管理員即使有舊管理範圍也須拒絕登入。
2. `webui-staff` 只將 account 的 WEBUI_ADMISSION 切到 staff。此時不再執行首次模型初始化。驗收明授使用權的同工可以聊天，無法操作教會後台或登入個人 NAS。未授權或已撤權者拒絕存取。
3. `nas-ro` 另行核准。先驗收中繼及 DSM 唯讀 ACL，核對 NAS 專屬身分除原三筆憑證外，僅增加一筆指定 RO 密碼的 Key Vault Secrets User。檢查密碼版本有效、禁止寫入與刪除、排除個人與系統及備份目錄。部署身分不讀取密碼，也無法代替維運者核對實際角色和 ACL。
4. 只為 `nas-ro` 系列步驟設定環境 secret `AI_NAS_RO_BINDING`。JSON 僅含 prefix（指定 RO 密碼的完整 Key Vault secret URI，含結尾斜線、不含版本）、version（32 位小寫十六進位版本）和 roots（15 個已核准的絕對共用根目錄陣列）。流程核對 URI 和目錄清冊摘要。不可填帳密或使用者名單，不公開範本與原始回應。
5. 核對 `nas-ro` 僅增加該版本參照與 account 專用的 `/run/secrets/nas-ro/password` 掛載，以 NAS_SERVICE_RO_ENABLED 和 NAS_SERVICE_RO_ROOTS 取代 NAS_FILES_ROOT。保留 mTLS 與中繼設定，身分 lifecycle 維持 None。驗收兩種角色僅能搜尋及讀取核准目錄，跨帳號重用結果、撤權後重讀、存取排除目錄與寫入都必須拒絕。

切換中繼期間先停止 NAS 呼叫並排空現有工作階段。依 azure-infra 的 tools/nas-files 手冊，以原 N2 成品回復命令移除個人中繼，再用已審核的清冊及成品以 `--service-ro` 預演、安裝、驗收。兩種模式不可同時運作。DSM 搜尋不帶掛載欄位，故列出檔名及讀取前後均須成功核對 List.getinfo。若回到個人模式，保持 NAS 呼叫停止，先以 `--service-ro` 回復，再重裝原 N2 二進位檔及服務單元。確認原個人中繼、ACA 掛載與入口皆一致後才恢復呼叫。

復原時自實際到達的階段倒序執行，每步重新預覽與核准。先以 `nas-ro-rollback` 退回原個人 NAS 掛載，確認新版本健康後才用 `nas-ro-cleanup` 移除 App 層 RO 參照，再另行撤銷專用密碼讀權。視需要以 `webui-staff-rollback` 限回全域管理員，再用 `webui-global-rollback` 回到原 N2 映像。候選版未接手、歷史修訂仍引用秘密、main 或收據改變時，保留現場與最後健康版本，另行審查，不可跳階或改用舊 webui-rollback。

### 縮小 NAS 唯讀範圍與啟用兩份規則

1. 先核對現行十五目錄及舊映像 RO_BASE。原 AI_NAS_RO_BINDING 保留供舊版比對。新版只接受十二目錄摘要。先前的 nas-ro 與 nas-ro-account 不適用本版。
2. 在受控工作區執行 `python3 -B infra/compile_guide.py <本機草稿目錄>`。只輸出摘要與統計。核對兩份規則、索引及主題建議後，以受保護輸入將同一函式的 UTF-8 結果原樣寫入 ai-bootstrap 的 AI_NAS_RO_GUIDE，不加換行。只包含非機密規則與主題對應位置，套用後可由有權讀取容器設定的人員查看。不得放入私人資料、子目錄路徑、憑證或文件內容。更新盤點需重新審查輸入、輸出摘要和新收據。
3. 使用本次 main 的收據預覽 nas-ro-scope。核對只替換 account 映像、NAS_SERVICE_RO_ROOTS、NAS_SERVICE_RO_GUIDE。保持 staff、密碼、憑證版本、掛載、身分、chat、document-worker 與其他服務不變。不得以本機命令直接更新工作負載。
4. 經核准後，排空操作，先停止舊中繼，確認舊工作階段不再可用。依中繼安裝流程核對新執行檔和十二目錄清單。以相同摘要重跑受保護流程，舊修訂退出後才啟用十二目錄中繼。驗證登入、範圍、兩種規則、目錄建議與合成檔案。只有明確同意才送交模型。
5. 驗收失敗時停止中繼，使用同一收據另行預覽及核准 nas-ro-scope-rollback，保留較窄的中繼限制。回復會還原舊帳號容器及其原始設定，舊選單會顯示十五項，因此未重新核准前保持 NAS 停用。不可還原較寬的中繼或繞過檢查。回復映像不影響已發布的規則紀錄。

## 既有服務的用量統計發布

以同一版 main 通過 CI 及發布的收據依序執行 Bootstrap private AI。每一步先將 reviewed 留空，核對來源與目標摘要，核准後再帶該步輸出的 Review SHA256。每次操作都重新核對來源。若 main、版本、設定或執行紀錄改變，先停止並重做預覽。此流程不切換預算、不修改 NAS 範圍或外部路由。來源基準為十二目錄版，使用既有的 AI_VERSION_PINS、AI_ROUTES_JSON、AI_NAS_FILES_BINDING、AI_NAS_RO_BINDING、AI_NAS_RO_GUIDE。

1. `usage-migrate` 僅對原有手動 Job [單次指定執行映像](https://learn.microsoft.com/en-us/rest/api/resource-manager/containerapps/jobs/start?view=rest-resource-manager-containerapps-2025-07-01)，保留 Job 定義及資料庫權限。先核對 schema.sql 與鎖定風險，安排低流量時段。執行上限 120 秒，零重試。若失聯，先核對 execution 狀態，不得盲目重送。
2. `usage-inference` 須附上一步驗證成功的 migration_execution。只替換 inference 映像，保留供應商上限與路由。驗證 /readyz 及健康版本完全接手。
3. `usage-webui` 只替換 account 映像及新增 chat 的 ENABLE_FORWARD_USER_INFO_HEADERS=true。維持 chat 僅連回環代理，禁止外部模型直通。上版前排空 WebUI，既有分頁可能需要重新登入。上版後核對管理員與一般同工隔離、撤權、分頁與用量歸戶。
4. 如需回復，先以 `usage-webui-rollback` 還原 account 並移除轉送設定，再以 `usage-inference-rollback` 還原 inference。尚未切換的階段不必回復。原有 writer 可繼續寫入，新欄位允許空值且不得逆向刪除。若候選版失敗而舊版仍承接 100%，核實健康狀態和設定，請勿覆蓋進行中的變更。

## Laptop-audio 工作機發布

先完成用量版驗收。確認 inference 與 account 均使用已核准的用量版映像，chat 保留回環轉送。以下各步只用工作機版 main 的新發布收據，先留空 reviewed 預覽，核准後填入當步摘要。任何其他差異都停止。既有文件儲存、生命週期、模型和費率保持原設定。

1. `worker-migrate` 僅覆寫一次手動執行，沿用原 Job。核對 hhc_ai 新增 ai_worker_job 及兩個部分唯一索引。無自動授權。由資料庫擁有者核對既有 AI 執行身分，經獨立審查只授此表 SELECT、INSERT、UPDATE、DELETE。DELETE 僅用於下次確認時清除滿 30 天已結案紀錄，保留結果未知的工作。不得新增用量帳本刪除權、DDL、跨服務角色或擴大預設權限。確認 WebUI、工作機和其他服務均無表權限。
2. `worker-inference` 帶入當版成功的 migration_execution，僅改 API 映像。/readyz 檢查結構和執行權限。派工沿用四條連線的池，每個副本同時最多一個派工交易，三秒逾時。認領和第一次執行前由 account 重驗管理員，交易中核對工作、使用者和工作階段。工作機無資料庫憑證。
3. 另審工作機專用隨機認證、安全交付與 caller-webui 僅限 hhc-webui-worker-token 的讀權。受保護環境 ai-bootstrap 的 AI_WORKER_BINDING 僅填 usageDigest（用量版 64 位映像摘要）及 version（Key Vault 秘密的 32 位版本），均為小寫十六進位。禁止填入密碼、Bearer 或自訂網址。
4. `worker-webui` 僅更新 account 映像並加入 HHC_WORKER_TOKEN 的固定版本參照。caller-webui 為同一 App 的共用身分，容器之間無獨立 Azure 身分隔離。原生工作機僅以合成資料驗證。一般同工、未登入及無效裝置認證均應被拒，核對兩位管理員互不可查、撤權、重播、結果未知與斷線補報。
5. 回復時先停派並核對現場結果。`worker-webui-rollback` 還原用量版 account 並移除環境參照。舊修訂退出後以 `worker-webui-cleanup` 單獨移除 App 的 worker-token 參照，最後才可用 `worker-inference-rollback` 回復 API。保留工作表與收據。憑證及權限撤除另審，不盲目重送失聯工作。

## 既有工作機版本後啟用個人聊天

`worker-webui-history` 僅接受既有 2f382886 的 account 與 inference、原工作機綁定和固定版本。沿用原 AI_WORKER_BINDING。預覽只換 account 映像並將 chat 的 USER_PERMISSIONS_CHAT_TEMPORARY_ENFORCED 從 true 變為 false。若任一分享、管理員閱覽、跨對話記憶、工具伺服器或持久化設定開啟，拒絕操作。不得以一般 bootstrap 取代此步驟。沒有新增資料庫或 migration。

正式切換前須核准將普通聊天及標題保存於 WebUI 資料庫，向同工說明臨時聊天及刪除方式。以兩個測試帳號分別核對側欄、重登、續聊、跨帳號拒絕、臨時對話不留存、撤權及單筆刪除。不要使用真實同工資料。`worker-webui-history-rollback` 另行預覽，回復原 account 和強制臨時模式。回復不清除已保存的對話，保留資料待另行核准處理。

### AI 工作階段續期

個人聊天已啟用後，`worker-webui-session` 只切換 account 映像，`worker-webui-session-rollback` 回到 2de07698 的個人歷史版本。沿用原發布收據格式及 AI_WORKER_BINDING。兩方向均核對原推論版本、工作機綁定、個人聊天及停用的分享與工具設定。依序核對發布收據、預覽摘要、核准與正式流量。換版會重建記憶體工作階段。

預設登入仍走 HHC Account。可見且最近有操作的分頁會在到期前三分鐘要求一次性 PKCE 挑戰，經相同站台的 HTTPS 子網域以 prompt=none 取得新授權。回呼不呈現頁面、不改 Cookie，也不要求放寬 Gateway 的框架限制。瀏覽器需允許同站台 HHC Cookie。驗收時以兩個測試身分檢查跨過 15 分鐘後的續聊、登出及舊分頁、換帳號和撤權，禁止在日誌保存授權網址或權杖。

### 個人聊天版面儲存

`worker-webui-view` 僅從已啟用自動續期的 87c91fdb 切換 account 映像。推論版本固定為 2f382886，聊天容器、個人歷史、臨時對話選項、工作機綁定、NAS 與權限設定均不變。以同一份發布收據分別預覽、核准切換或 `worker-webui-view-rollback` 回復。回復只將 account 映像還原至 87c91fdb，不清除已有的版面或聊天資料。換版後可能需要重新登入。

驗收時以合成對話測試本人儲存和重開版面，確認臨時對話、已分享對話、其他帳號及撤權後的舊分頁不能寫入。勿記錄對話內容或識別碼。

## 共用人格

`worker-webui-soul` 只從 #38 的 cbc4bdff 更新 account 映像，需先確認版面修正已上線。沿用同一份發布收據預覽、核准與 `worker-webui-soul-rollback` 回復。回復時還原 cbc4bdff，保留已存的人格版本，舊版不載入。聊天、NAS、工具與推論設定不變。日後管理員可直接在「AI 全域設定」調整 SOUL.md。

## Google Drive 與 OneDrive 首次掛載

1. 先驗收 #39 的 account 映像 `c7c16c0a…ace1d523`、既有工作機與十二目錄 NAS。另行審查資料庫及密鑰。以遷移身分在 `hhc_ai` 執行 [mcp_links.sql](../mcp_links.sql)，核對 `ai_mcp_registry` 僅有一筆空白設定。專用 `hhc_mcp_links` 對 `ai_mcp_connection` 只需 SELECT、INSERT、UPDATE，對 `ai_mcp_registry` 只需 SELECT、UPDATE。WebUI 發布不會建表、授權或寫入 Key Vault。
2. 按 [MCP 契約](../MCP.md) 核對已發布的共用 Skill、OAuth 用戶端和回呼。目錄只登錄本次核准的 Google Drive、OneDrive，OAuth 用戶端密鑰分檔，不填入目錄。本批未掛 Canva。資料庫連線使用 `postgresql` 及 `sslmode=verify-full`。資料金鑰為獨立的 32 位元組隨機值，採標準 Base64。已有連結時不可直接替換該金鑰。
3. 另行建立專用使用者指派受控身分 `hhc-ai-api-webui-mcp`。只給此身分下列五筆逐項的 Key Vault Secrets User 讀權，既有 `caller-webui` 與 NAS 身分不增加權限。部署身分需要讀取與指派此專用身分的權限。App 的 `identitySettings` 將 MCP 身分限定為 `lifecycle=None`，供平台解析密鑰參照，容器不直接使用此身分取得權杖。
4. 沿用 `AI_WORKER_BINDING`。在受保護的 `ai-bootstrap` 環境設定變數 `AI_MCP_VERSION_PINS`，JSON 物件只允許七個鍵。`clientId` 與 `principalId` 填入 MCP 專用身分對應的小寫 GUID，其餘五個鍵依下表第一欄填入 32 位小寫十六進位版本號。不可填入秘密值或網址。預覽與執行都會核對身分資源路徑和兩項識別碼。

| 版本鍵 | alive-vault 密鑰 | account 使用位置 |
|---|---|---|
| catalog | hhc-webui-mcp-catalog | /run/secrets/hhc-mcp/catalog.json |
| google-client-secret | hhc-webui-mcp-google-client-secret | /run/secrets/hhc-mcp/google-client-secret |
| onedrive-client-secret | hhc-webui-mcp-onedrive-client-secret | /run/secrets/hhc-mcp/onedrive-client-secret |
| database-url | hhc-webui-mcp-database-url | HHC_MCP_DATABASE_URL |
| data-key | hhc-webui-mcp-data-key | HHC_MCP_DATA_KEY |

在 Bootstrap private AI 使用同一份 main 發布收據。每步先留空 `reviewed`，核對預覽並取得核准，再填入該步摘要。收據、版本或來源狀態有變需重新預覽。

- `worker-webui-mcp` 在 App 綁定 MCP 專用身分，新增五個固定版本的 Key Vault 參照。僅更新 account 映像、增加兩個環境變數及一個含三檔的 Secret 掛載，保留 NAS 與工作機的身分及原有參照、聊天、文件容器與推論設定。換版後可能需要重新登入。驗證新修訂健康承接全部流量，確認匿名拒絕、一般同工不能管理工具。先維持停用，再按核准範圍逐一驗收帳號隔離、續期、撤權與解除連結。
- `worker-webui-mcp-rollback` 還原 #39 映像，移除兩個環境變數及該掛載，暫留 App 層五筆參照、MCP 專用身分及其生命週期限制。
- `worker-webui-mcp-cleanup` 只在回復版健康且確認為唯一作用中修訂後移除五筆參照並解除 App 對 MCP 專用身分的綁定，同時移除該身分的生命週期設定。保留身分資源、資料表、連結資料及 Key Vault 密鑰。撤銷讀權及供應商授權另行處理。若候選版未接手或狀態不明，先核對現場，避免跳階或重送。

離線驗收執行 `python3 -B infra/test_usage_release.py`。測試使用合成版本與模擬回應。

## 派工映像更新與回復

先確認 #37 已驗收，從該次發布收據核對線上 `account` 的完整映像摘要。將其 64 位小寫十六進位值填入受保護環境 `ai-bootstrap` 的 `AI_DISPATCH_ACCOUNT_BASE`，不加 `sha256:`。原推論映像固定為 `BOUND_IMAGE`（`2f382886…e2c146cb3`）。沿用 #37 的 `AI_MCP_VERSION_PINS`、工作機、NAS 及模型設定。整次切換與回復都必須保留同一份基準值及本次 main 的新發布收據。API 與 account 共用收據中的 `hhc-ai-api` 映像摘要。無資料庫遷移，`migration_execution` 保持空白。

| 依序執行 | 推論映像 | account 映像 |
|---|---|---|
| `dispatch-inference` | 原版換成新版 | 保持 #37 |
| `dispatch-webui` | 保持新版 | #37 換成新版 |
| `dispatch-webui-rollback` | 保持新版 | 新版回到 #37 |
| `dispatch-inference-rollback` | 新版回到原版 | 保持 #37 |

每一步先將 `reviewed` 留空，核對前版、後版和預覽摘要。取得當步核准才填入摘要執行。若只更新了推論服務，可直接回復該服務。每步只改一個容器的映像，核對另一服務與原有設定不變，確認健康修訂承接全部流量。先驗證原 #37 功能，再用合成工作核對使用者隔離及授權。不使用真實素材或重送結果不明的工作。基準、收據、綁定或修訂有變時停止並重新預覽。

## 個人 MCP 平台更新

使用發版收據中的 api 映像執行 dispatch-personal-webui，僅切換 WebUI account，固定推論服務為 #40 的已驗收映像。沿用既有 AI_DISPATCH_ACCOUNT_BASE、AI_MCP_VERSION_PINS 及派工與 NAS 參照，沒有新資料庫、金鑰或網路設定。preview 留空 reviewed，核准該次 SHA256 才套用。回復用同一收據的 dispatch-personal-webui-rollback，保留加密的個人設定但恢復舊入口。正式驗收包含匿名拒絕、全域管理員與同工個人介面、合成服務測試及既有共用 MCP 的連結入口。

## 原生 Function Calling 前置更新

使用同一個發布收據，依序預覽與核准 dispatch-native-inference（固定 #41 WebUI account）及 dispatch-native-webui（新版 account、DEFAULT_MODEL_PARAMS.function_calling=native）。推論使用一般 Chat Completions 的函式、工具結果以及保留原本的模型/用量契約，提供 WebUI embeddings 使用既有向量模型。先驗收聊天服務再切 Native 模式，現有工具介面保留至下一階段。回復依序使用 dispatch-native-webui-rollback 及 dispatch-native-inference-rollback，維持舊功能與既有資料。

## Open WebUI 原生工具整合

確認原生 Function Calling 前置更新已完成，將該次發布收據的完整 64 位 api 映像摘要填入受保護 `ai-bootstrap` 環境的 `AI_NATIVE_BASE`。本階段使用這個基準，預覽時同時要求推論服務及 account 位於該版本，且聊天已是 Native mode。沿用既有 MCP 五筆固定版本、NAS 及工作機綁定。

- `dispatch-native-integrated-webui` 使用新 main 發布收據，只更新 account 映像，開啟聊天容器的原生 MCP、Skills 及 Memory。預設連接本機代理的 HHC MCP，個人記憶預設關閉，啟用後使用既有 AI API 的 `text-embedding-3-small`。啟用固定版的 ENABLE_PLUGINS 母開關及 MCP 工具伺服器，維持 ENABLE_TOOLS、ENABLE_FUNCTIONS、ENABLE_TETHER 為 false。其他內建工具類別仍停用。推論映像固定為 `AI_NATIVE_BASE`。
- `dispatch-native-integrated-webui-rollback` 使用同一份收據與基準，還原 Phase 1 account 映像及原本的聊天環境變數，保留既有資料和 Native mode。

每步先留空 `reviewed` 取得預覽，核准摘要後執行。確認新修訂擁有全部流量、匿名拒絕、使用者和管理員的工具範圍、本人記憶設定及既有帳戶和聊天功能。兩個步驟均未新增資料庫遷移、受控身分、密鑰或公網入口。

### 原生個人記憶預設開啟

原生整合版 #43 驗收後，沿用既有 `AI_NATIVE_BASE`（#42 推論版）與完整 `AI_MCP_VERSION_PINS`。使用本次新 main 發布收據，先預覽 `dispatch-native-memory-default`。來源 account 固定為 #43 的 `98e459ce…c06cef8`，聊天仍為 Native mode，記憶預設需是 `{"memory":false}`。取得摘要核准後只更新 account 映像及 `DEFAULT_INTERFACE_SETTINGS` 的記憶預設為 `{"memory":true}`。其他聊天環境變數、工具、NAS、工作機、身分與秘密參照均沿用現有已驗收設定。

驗收新修訂健康、本人的記憶開關與已保存偏好、臨時對話及人員隔離。如需回復，使用同一份發布收據預覽 `dispatch-native-memory-default-rollback`，還原 #43 account 映像及 `{"memory":false}`。兩個階段保留記憶與聊天資料及其他設定。

### 瀏覽器標題與網站圖示

#44 已驗收後，先確認目前使用人數符合所用 Open WebUI 授權條款。沿用 `AI_NATIVE_BASE`（#42 推論版）、`AI_MCP_VERSION_PINS` 及新 main 發布收據，先預覽 `dispatch-native-branding`。來源 account 固定為 #44 的 `9215876e…7a10406`，Native mode 及預設記憶必須仍為 `{"memory":true}`。核准該次摘要後只替換 account 映像，提供瀏覽器標題「助理｜哈利路亞家教會」及官網 favicon。驗收入口、透過 SPA 切換對話後的瀏覽器標題與圖示、既有聊天和工具。若需回復，以同一收據預覽 `dispatch-native-branding-rollback`，還原 #44 account 映像。兩個階段皆保留全部 chat 容器設定、現有身分、秘密參照及 API 映像。

### 完整 Open WebUI 映像與原生網頁搜尋

#46 已驗收後，沿用 `AI_NATIVE_BASE`（#42 推論版）、`AI_MCP_VERSION_PINS` 及新 main 發布收據，預覽 `dispatch-native-full-web-search`。來源 account 固定為 #46 的 `257337c3…d889db5`，chat 固定為 `e7b26cf3…70e220` 的 slim 映像。來源與目的皆須為 Native mode、記憶預設開啟，推論及 document-worker 版本不變。核准該次摘要後，只將 account、chat 換成收據中 api、webui 的完整固定摘要，配合下列 chat 設定：

- 明確鎖定 `VECTOR_DB=pgvector`，沿用現有 PostgreSQL 及 OpenAI embedding 設定。首次 bootstrap 也保留 pgvector，避免完整映像預設的 Chroma。
- 開啟原生 web search、一般同工對應權限及模型預設功能，使用 DuckDuckGo/DDGS 的 DuckDuckGo backend。最多三個搜尋結果，搜尋與 loader concurrency 各 1。
- 使用 `safe_web` loader、10 秒 timeout、SSL 驗證。禁止 local fetch、環境代理與 HTTP redirect。內容最多 12,000 字元，公開檔案擷取大小限制 8 MB；本人附件上傳與程式執行均維持停用。

驗收新修訂接手全部流量、三個容器的 immutable image、既有個人記憶及 MCP，並測試一般聊天網頁搜尋與私網網址拒絕。若需回復，使用同一收據與 `dispatch-native-full-web-search-rollback`，還原 #46 account、slim chat 與先前環境設定。兩階段均不新增 Azure 身分、秘密、資料庫或儲存服務。

完整映像正式驗收後，將其 `webui` 完整 64 位摘要填入受保護 `ai-bootstrap` 環境變數 `AI_WEBUI_RUNTIME_BASE`。這個變數供後續原生個人附件及 MCP config-only 階段使用，驗證該固定 runtime、完整搜尋設定及 `{"memory":true}`。回到舊 slim 時清空此變數，config-only 階段會驗證舊版 profile。其他發布階段從各自的固定基準及發布收據取得映像。

### P2A 原生個人附件

1. 確認 #47 正式驗收完成，核對 `FULL_ACCOUNT_BASE` 為該次正式收據的 api 摘要。`AI_WEBUI_RUNTIME_BASE` 固定為該次已上線完整 chat 映像，`AI_NATIVE_BASE` 保持 #42 推論版。沿用目前 MCP、NAS 和工作機設定。未核對 #47、查無完整 runtime 或摘要不符時停止。
2. 上版前由具備讀權的操作者另行核對 azure-infra #277 已套用。確認 `hhcaidocuments` 只允許私網 HTTPS、拒絕共用金鑰，`webui-files` 為私有容器，`documents/` 的到期規則不涵蓋新容器。核對 `hhc-ai-api-caller-webui` 在此容器有 Storage Blob Data Contributor，查明繼承授權且無帳戶層級擴權。部署角色沒有儲存容器及 RBAC 清單讀權，發布流程會比對 Azure 受控身分、App 綁定及既有 account 設定。不得以流程成功代替上述驗收。
3. 以 P2A 發布收據先預覽 `dispatch-native-personal-files`，核准摘要後才切換。只採用收據的 api 更新 account，chat 映像不動。chat 使用同一個 caller-webui 用戶端識別碼，透過 Azure 受控身分存取 `https://hhcaidocuments.blob.core.windows.net/webui-files`，不新增密鑰。將既有 DDGS 後端調為原生 `auto`（正式網路中的 DuckDuckGo 單一後端曾回報無結果，`auto` 已在同一 runtime 用公開查詢取得三個來源）。啟用原生文字附件與完整上下文，每檔 7 MiB、每輪新增一份、同一對話最多四份，限定 txt、md、csv、pdf、docx、pptx、xlsx。略過附件向量檢索，PDF 內容上限 8,388,608 位元組及 120,000 字元，不取圖片。停用儲存快取，另驗收暫存清理。維持視覺、網頁上傳及程式執行關閉。後續 MCP 設定更新、清理和回復皆須保留已上線的完整附件設定。
4. 在唯一健康修訂承接所有流量後，以合成檔驗收本人上傳、讀取、跨修訂持久化、刪除、跨帳號拒絕及超限拒絕。共用受控身分不會代替應用層的個人驗權。使用同一收據預覽 `dispatch-native-personal-files-rollback`，另經核准後還原 #47 account 和原本 chat 設定。回復不刪除 Blob、資料表或角色，舊版可能無法再讀取已上傳的附件。

### P2B 原生圖片理解

1. 完成 P2A 正式驗收後，將 #48 收據的 api 完整摘要與正式 account 核對，填入 `FILES_ACCOUNT_BASE` 再送審。未填或不是 64 位十六進位摘要時，四個圖片階段都會停止。受保護的 `AI_NATIVE_BASE` 保持 #42 推論版，`AI_WEBUI_RUNTIME_BASE` 保持 #47 完整 chat 映像。沿用已核准的 MCP、NAS、工作機及 P2A 私人 Blob 設定。各步都使用同一份 P2B main 發布收據，分開預覽、核對摘要、核准、執行及驗收。
2. `dispatch-native-vision-inference` 只將推論服務升到收據的 api 映像。確認新修訂健康、承接 100% 流量、文字聊天與工具續回合正常。WebUI 必須仍在 #48，圖片功能保持關閉。此時不要執行其他設定更新。
3. `dispatch-native-vision-webui` 要求推論已在本次版本。只將 account 換成相同 api 映像、將 chat 的 `DEFAULT_MODEL_METADATA.capabilities.vision` 改成 true、在 `ALLOWED_FILE_EXTENSIONS` 加入 png、jpg、jpeg。維持 chat 和 document-worker 映像、檔案儲存身分、原生工具、搜尋、記憶及其他環境設定。確認新修訂健康且承接全部流量再開放使用。
4. 用兩個已授權帳號和合成圖驗收本人上傳、預覽、重新登入與跨帳號拒絕。文件處理器將 PNG 或 JPEG 正規化為最多 700,000 bytes 的 PNG。原生 `process=false` 儲存圖片，避免文件擷取。驗證 Blob 持久性、下載暫存與本人刪除。上游 Azure 儲存實作可能將讀取的檔案暫存在容器內，`STORAGE_LOCAL_CACHE=false` 本身不能證明讀取後隨即清除。另驗收文字文件搭配圖片、工具續回合、換圖、刪舊圖及刪最新圖後的追問。每輪只向推論送最新一張，維持非圖片 1 MiB 和 64 則訊息的既有限制。
5. 若只完成推論階段，可預覽 `dispatch-native-vision-inference-rollback` 回復 #42。WebUI 已切換時，先預覽 `dispatch-native-vision-webui-rollback`，還原 #48 account 與兩項聊天設定，驗收後才可回復推論。回復不刪除 Blob 或聊天記錄。舊 account 無法解讀圖片對話，已有此類對話時請先評估影響，優先保留相容版本修正。

### 共用 MCP 設定更新及 Canva

原生工具整合版正式驗收後，可沿用目前 account 映像的成功發布收據更新共用 MCP 設定，毋須變更程式或重新發布映像。`AI_NATIVE_BASE` 保持前置推論服務版本。設定更新支援 #43 的記憶預設關閉與新版預設開啟，沿用當前值。先確認已存在核准的新版 catalog 密鑰版本；若加入 Canva，另需於 `alive-vault` 保管 `hhc-webui-mcp-canva-client-secret` 並給既有 MCP 專用身分單項讀權。準備這些憑證和授權需另依正式流程處理。

受保護環境的 `AI_MCP_VERSION_PINS` 使用目前完整綁定。`AI_MCP_CONFIG_DESIRED` 為 JSON，只允許 `catalog`（必填）及 `canva-client-secret`（要配置 Canva 時必填），各為對應的 32 位固定版本。省略 Canva 代表欲移除這項掛載。現有身分、Google、OneDrive、資料連線及資料金鑰的版本都從目前綁定沿用。保留目前與欲切換兩份參數供回復。

| 階段 | 作用 |
|---|---|
| `dispatch-native-mcp-config` | 以新版本別名綁定 catalog 與選用 Canva 憑證，更新 account 專用 Secret volume；保留舊版本參照直到新修訂擁有全部流量。 |
| `dispatch-native-mcp-config-cleanup` | 確認新修訂為唯一作用中修訂後，清除未掛載的舊 App secret 參照。若沒有舊參照需清除，略過此步。 |
| `dispatch-native-mcp-config-rollback` | 還原原 catalog 及 Canva 掛載，適用於 cleanup 前後。仍使用同一份發布收據及兩份切換參數。 |
| `dispatch-native-mcp-config-rollback-cleanup` | 確認回復修訂為唯一作用中修訂後，清除未掛載的新 App secret 參照。若沒有新參照需清除，略過此步。 |

每階段先預覽核對固定版本、掛載及 SHA-256，再以核准摘要執行。保留舊憑證在 Key Vault，cleanup 只移除 Container App 未使用的參照。四階段都以現有 account 映像執行，查核 Native mode、既有身分及其他容器設定。P2A 及更早版本要求推論保持 `AI_NATIVE_BASE`。P2B 要求推論與 account 均符合本次 main 收據的 api 摘要，保留原生圖片與個人附件設定。若新修訂未確認接手或狀態不符，先查明修訂狀態與實際掛載再預覽後續階段。

功能驗收及所需 cleanup 通過後，才更新 `AI_MCP_VERSION_PINS`：`catalog` 改成新版本，`catalogRef` 寫入 `mcp-cat-` 加該版本前 12 位小寫十六進位字元（若 catalog 未換版本，沿用原有 `catalogRef` 或無此鍵），依實際狀態新增或移除 `canva-client-secret`。Canva 的參照名稱自動從版本導出 `mcp-cva-` 加前 12 位，完整 32 位版本仍須核對。若需回復且已更新參數，先恢復原先兩份參數，再依 rollback 流程執行並恢復目前綁定快照。

### P3A 瀏覽器 Python 預備驗收

使用受保護流程 `dispatch-native-python-webui` 及 `dispatch-native-python-webui-rollback`。P2B 驗收後，以同一份 api 收據核對 account 和 inference 的正式摘要，填入 `VISION_IMAGE`。將已驗證的 #47 完整版 chat 摘要填入 `PYTHON_RUNTIME`，並與 `AI_WEBUI_RUNTIME_BASE` 核對。`AI_NATIVE_BASE` 保留 #42，供先前階段回復。待填值會阻擋 P3A。發布及回復使用同一份 P3A main 收據，逐次核對預覽摘要後才執行。本次預覽只允許換成該收據的 api（account）與 webui（chat）兩個映像，並調整下列 chat 設定。完整 chat 映像沿用固定版 Open WebUI，在原有系統套件升級中加入 libmariadb-dev、libmariadb3、mariadb-common。先確認 CI 映像掃描及完整 WebUI 驗收通過。沿用 P2B 的影像、檔案、儲存、工具、權限、記憶與搜尋設定，不新增密鑰。

| chat 設定 | P2B | P3A |
| --- | --- | --- |
| ENABLE_CODE_INTERPRETER | false | true |
| USER_PERMISSIONS_FEATURES_CODE_INTERPRETER | false | true |
| CODE_INTERPRETER_ENGINE | 未設定 | pyodide |
| DEFAULT_MODEL_METADATA.capabilities.code_interpreter | 未設定 | true |
| DEFAULT_MODEL_METADATA.builtinTools.code_interpreter | false | true |

兩端均維持 ENABLE_CODE_EXECUTION=false、defaultFeatureIds=["web_search"]。推論固定為 P2B，文件處理器、Blob 和 PostgreSQL 不變。離線執行 `python3 -B infra/test_usage_release.py` 檢查正向和反向設定及漂移拒絕。

- 發布前，`AI_WEBUI_RUNTIME_BASE` 和正式 chat 都須為 #47 的 `PYTHON_RUNTIME`。以同一份 P3A 收據核對新 account 與 chat 摘要，確認新修訂健康並接手 100% 流量。驗收後依受保護環境變更流程將 `AI_WEBUI_RUNTIME_BASE` 更新為該收據的新 webui 摘要。保留程式中的 #47 常數。
- 後續 MCP 設定、清理及回復階段均以同份 P3A 收據驗證現行 account 與 chat，並要求 `AI_WEBUI_RUNTIME_BASE` 與新 chat 相符，保留瀏覽器 Python 功能和 P2B 推論版本。
- 回復前，現場 account、chat 及 Python 設定必須完整符合 P3A。若剛切換且尚未更新受保護變數，也可在變數仍為 #47 時預覽回復。核准後依表反向還原，切回 P2B account 與 #47 chat。回復也會撤回此次套件修正。驗收完成後將 `AI_WEBUI_RUNTIME_BASE` 核回 #47。

兩種 HHC 身分均可手動勾選。Python 在目前頁的 Pyodide iframe 執行，頁內不同對話可能共用 /mnt/uploads，處理新任務前可先下載成品再重新整理。工具輸出仍會交給模型。測試指向已驗證的 v0.14.2 原始碼和離線套件目錄，用 HHC_PYODIDE_UPSTREAM、HHC_PYODIDE_ASSETS、MCP_TEST_ESBUILD、MCP_TEST_PLAYWRIGHT 及選用的 HHC_PYODIDE_CHROMIUM 執行 `go test -count=1 -v -run TestNativePythonBrowser`。確認 TXT、CSV、XLSX 計算、圖表、Office 產製和下載、另一身分登入清空舊 iframe 及登出。iframe 限制腳本和連線至本站 /pyodide/，需在瀏覽器驗證跨來源 fetch 被擋。測試無法證明瀏覽器完全斷網，也未覆蓋導覽或所有側通道。每次更新上游需重驗 srcdoc 及正式 Gateway 路徑。

### P4A 原生前景子代理

使用受保護的 `dispatch-native-subagents-webui` 和 `dispatch-native-subagents-webui-rollback`。P3A 正式驗收後，以同一份 #51 收據的 api 和 webui 摘要分別填入 `PYTHON_ACCOUNT_BASE` 和 `PYTHON_CHAT_BASE`。核對 `VISION_IMAGE` 與正在服務的 P2B inference 一致，確認正式 chat 和 `AI_WEBUI_RUNTIME_BASE` 均為 `PYTHON_CHAT_BASE`。保留 #47 的 `PYTHON_RUNTIME` 作為 P3A 回復目標。`AI_NATIVE_BASE` 保留 #42。任何待填值、映像摘要不符或環境漂移均會阻擋。P4A 使用同一份 main 收據的 api 和 webui 摘要，並一次更新 account 與 chat 映像；inference、document-worker、既有 PostgreSQL、Blob、MCP 掛載、記憶、搜尋與 Python 設定均依原本核對。前景子代理需要本版 chat 的伺服器端修補。

| 容器 | 設定 | P4A |
| --- | --- | --- |
| account | WEBUI_NATIVE_SUBAGENTS | true |
| chat | ENABLE_SUBAGENTS | true |
| chat | USER_PERMISSIONS_FEATURES_SUBAGENTS | true |
| chat | SUBAGENTS_MAX_CONCURRENT | 2 |
| chat | SUBAGENTS_MAX_ITERATIONS | 6 |
| chat | SUBAGENTS_MAX_OUTPUT | 6000 |
| chat | SUBAGENTS_MODEL_IDS | hhc-chat,gpt-6.1-terra,gpt-6.2-sol,gpt-6.3-astra |
| chat | DEFAULT_MODEL_METADATA.builtinTools.subagents | true |

正反向均核對 `DDGS_BACKEND=auto`、`CODE_INTERPRETER_ENGINE=pyodide`、`ENABLE_CODE_EXECUTION=false` 和 `ENABLE_AUTOMATIONS=false`。P4A 回復時移除這些 P4A 新增設定、還原原有 metadata，切回已核對的 P3A account 和 chat；保留聊天及文件資料。先確認舊版對已開啟的子聊天原生分頁相容性；P3A 沒有子聊天分頁持久化和查詢功能，若已開啟這些分頁，回復前先於 P4A 關閉並保存布局。

所有可用 AI 的同工均可在個人已儲存的聊天使用原生委派工具。每個 parent turn 綁定登入工作階段、當前 Account 身分和角色、WebUI user、助理訊息及短效能力，最多兩個子代理，期限 90 秒。依本人授權取得搜尋、唯讀 NAS／MCP、Skills 及全域管理員的唯讀後台資訊。子代理使用四款共同模型與現行額度，事件及用量歸本人；登出、撤權或取消後拒絕新的子代理呼叫，已送出的模型請求仍正常結算。子代理停用自動化、遞迴派工、計時器、任意訊息、個人記憶寫入、Python 執行及 HHC 異動。需要對教會後台或 Windows 發出異動時由原聊天使用既有本人確認流程。父聊天的 Python、個人檔案和影像功能沿用 P3A；只有父聊天實際附件可由上游原生委派選取，尚須正式合成驗收。

通過合成驗收後，將 `AI_WEBUI_RUNTIME_BASE` 更新為已服務的 P4A chat 摘要。MCP config-only 使用同一份 P4A 發布收據，核對 account、chat 與 P2B inference，保留全部 P4A/P3A 功能與 `DDGS_BACKEND=auto`。回復時以原 P4A 收據和當前 MCP 綁定重新預覽。正式 account 和 chat 必須符合該收據，`AI_WEBUI_RUNTIME_BASE` 可為 P4A chat 摘要，或尚未更新的 #51 摘要。確認只還原到 P3A 的 #51 映像和設定且保留 MariaDB 修補後執行。回復驗收後將 `AI_WEBUI_RUNTIME_BASE` 核對或還原為 #51 的 `PYTHON_CHAT_BASE`，後續 MCP config-only 使用 #51 收據。

本機可用 `python3 -B infra/test_native_subagents_patch.py <v0.14.2 原始碼>/backend/open_webui` 驗證 upstream 修補與合成 child JWT、事件及 header 契約；CI 另對實際建置出的 runtime 執行相同 fixture。 `python3 -B infra/test_usage_release.py` 驗證正反向精確差異、MCP config-only、錯誤 pins 與環境漂移拒絕。正式切換後，以 admin 與 user 兩種已授權身分，使用合成文字和共用額度檢查同一聊天兩個不同模型的子代理、狀態與回傳、分頁、額度歸戶、登出與取消、唯讀工具、父聊天異動確認及既有搜尋、檔案、圖片、Python。不由離線 fixture 推定已完成正式端到端驗收。

背景自動化保留待辦。需要 Account API 新增專用、最小的服務身分 admission 契約，在排程執行與工具呼叫當下確認持久化的本人授權版本及當前角色；現行 WebUI 登入用戶端和其他服務的 Account 私有憑證均無該契約。

### 官方 OIDC 模式的後續 sidecar 和 MCP 設定發布

官方 OIDC 模式完成初次切換後，優先沿用已驗收的官方 WebUI 及推論映像。新的 `AI_NATIVE_OFFICIAL_BASE` 受保護變數記錄目前三個已驗收映像的完整 64 位摘要，使用 JSON 鍵 `inference`、`account`、`chat`。沿用原 `AI_NATIVE_OFFICIAL_PINS` 和完整 `AI_MCP_VERSION_PINS`；固定 Key Vault 版本，不讀取實際秘密。

| 階段 | 唯一核准變更 |
|---|---|
| `native-official-inference-refresh` | 以 main 的不可變收據更新推論映像，保留所有已啟用的功能、環境變數、限額、身分及其他容器。 |
| `native-official-inference-refresh-rollback` | 沿用該收據及更新前的 baseline 回復推論映像，維持現有設定。 |
| `native-official-account` | 以 main 的不可變收據更新 account sidecar 映像，保留 inference、官方 chat、文件容器、所有設定和綁定。 |
| `native-official-account-rollback` | 沿用該收據及更新前的 baseline 還原 account 映像。 |
| `native-official-mcp-config` | 更新固定 catalog 及選用的 Canva 憑證掛載，完整保留既有程式映像。 |
| `native-official-mcp-config-cleanup` | 新版獨自健康承接流量後移除舊 App secret 參照。 |
| `native-official-mcp-config-rollback` | 以原 catalog 與舊掛載回復。 |
| `native-official-mcp-config-rollback-cleanup` | 回復版獨自健康承接流量後移除不再使用的新參照。 |
| `native-official-skill-sharing` | 只在 chat 容器新增原生 Skill 的兩項分享權限，使本人能自願分享文字規則給已登入同工。 |
| `native-official-skill-sharing-rollback` | 移除上述兩個環境變數，回到原設定。 |
| `native-official-background-tasks` | 開啟原生背景記憶整理、自動標題、自動標籤、後續問題與並排多模型功能。 |
| `native-official-background-tasks-rollback` | 恢復上述五項為 false；保留本人現有記憶、對話和其他設定。 |
| `native-official-attachment-capacity` | 僅替換 chat 容器 `FILE_MAX_SIZE`（7→25 MiB）與 `FILE_MAX_COUNT`（4→10）。 |
| `native-official-attachment-capacity-rollback` | 恢復為 7 MiB、4 件，保留已儲存的私人附件。 |
| `native-official-image-inference` | 換用本次發布的 AI API 映像並加入 `AI_WEBUI_NATIVE_IMAGES=true`；WebUI 保持現行映像與未開放圖生狀態。 |
| `native-official-image-webui` | 已驗收圖生推論且固定新版 inference 後，只開啟 chat 容器原生圖生設定與模型 capability/category。 |
| `native-official-image-webui-rollback` | 恢復原圖生關閉設定及原模型 capability/category，保留已建立的使用者圖片。 |
| `native-official-image-inference-rollback` | 確認 WebUI 圖生已關閉，移除推論 flag 並回復原 inference 映像。 |
| `native-official-personal-productivity` | 開啟 chat 原生筆記、畫布、行事曆、成品、待辦和資料夾任務的工具類別及 `ENABLE_TASKS=true`。 |
| `native-official-personal-productivity-rollback` | 恢復六個模型工具類別及原任務設定，保留原生已儲存的資料。 |
| `native-official-nas-rw` | 只在 account 啟用核准 NAS RW pilot，加入專用身分、六筆固定 secret references、專用 mount 及五個環境欄位。映像、RO 與其他功能不變。 |
| `native-official-nas-rw-rollback` | 先移除 account 的 RW 環境與 mount，保留既有加密備份及 app-level 身分和固定 references。 |
| `native-official-nas-rw-cleanup` | 確認只有無 RW mount 的目前修訂版仍 active 後，才移除專用身分和六筆 references。 |
| `native-official-weekly` | 已驗收固定 NAS 快照和現有中繼後，以 main 收據更新必要的 account、document-worker 映像，並僅啟用兩項原生週報查詢設定。映像已吻合時只有設定變更。 |
| `native-official-weekly-rollback` | 撤回兩項週報查詢設定，保留目前已驗收映像和其他功能。 |

Skill 分享階段使用同一份目前 main 發布收據及 `AI_NATIVE_OFFICIAL_BASE`。唯一差異為 `USER_PERMISSIONS_WORKSPACE_SKILLS_ALLOW_SHARING=true` 和 `USER_PERMISSIONS_WORKSPACE_SKILLS_ALLOW_PUBLIC_SHARING=true`。不修改任何 Skill、既有分享授權、其他功能設定或程式映像；兩項分享設定必須同時存在或同時省略。回復只撤回分享能力，已由本人建立的授權可由本人撤回。Account-only 與 MCP config-only 階段保持目前的完整分享設定。驗收使用本人合成 Skill 的 `user:* read` 授權，確認其他同工只能讀取該 Skill、匿名拒絕及其他私人 Skill 不受影響。

背景任務階段只將 `ENABLE_MEMORY_BACKGROUND_REVIEW`、`ENABLE_TITLE_GENERATION`、`ENABLE_TAGS_GENERATION`、`ENABLE_FOLLOW_UP_GENERATION` 和 `USER_PERMISSIONS_CHAT_MULTIPLE_MODELS` 設為 true，回復時設回 false。沿用原生個人記憶設定及每 10 個使用者回合的預設整理頻率；臨時對話沒有背景記憶、標題或標籤，後續問題可在當次對話即時產生。各原生任務與並排模型各自呼叫 AI API，重新查驗 Account 授權並以獨立請求識別碼計入同工本人及既有共用模型額度。一次背景整理可在同一多模型回合的不同模型結果後各自執行。

附件容量階段只改兩項原生上傳限制，Gateway 必須先完成匹配的 26 MiB HTTP 請求上限發布與驗收。既有 PDF 擷取 8 MiB/120,000 字元及 AI API 一次模型請求上限保留。原生官方設定發布流程依序檢查分享、背景任務與附件容量各自完整的兩種狀態，獨立保留；均使用相同的 `AI_NATIVE_OFFICIAL_BASE`，不改映像版本資訊。

圖生推論階段須先確認 OpenAI 模型實際可用及原共用預算契約，以正式 main 收據的 API 摘要進行唯讀預覽、核准切換及實測，先記錄原 `AI_NATIVE_OFFICIAL_BASE.inference`。驗收成功後將該欄位更新為新版摘要，才進入 WebUI 圖生設定預覽。只開啟原生 `ENABLE_IMAGE_GENERATION`、`USER_PERMISSIONS_FEATURES_IMAGE_GENERATION` 及 `DEFAULT_MODEL_METADATA` 的 image_generation capability/category，沿用現有預設功能選取（不預設開啟圖生）；引擎 openai、模型 gpt-image-2.6-flare、1024×1024、quality low、`IMAGES_OPENAI_API_BASE_URL` 指向既有原生 AI API、現有 native-embedding 憑證參照、`ENABLE_IMAGE_EDIT=false`。如需回復先執行 WebUI rollback，維持新版 inference pin 直到 WebUI 已驗收關閉；再還原原 inference baseline pin 並以同一收據預覽 inference rollback。其餘原生設定發布接受並保留已核准的圖生狀態。全部階段不取得 Key Vault 實際憑證內容。

個人生產力階段同樣維持現行映像及 `AI_NATIVE_OFFICIAL_BASE`，只更新 `DEFAULT_MODEL_METADATA.builtinTools` 中的 `notes`、`canvas`、`calendar`、`artifacts`、`todos`、`tasks` 六個類別與新增 `ENABLE_TASKS=true`。圖生和生產力配置可獨立開關，保留其餘模型欄位及使用者權限。原生工具以目前發起者的帳號和資料夾授權存取內容，既有個人資料和分享授權不變，回復不刪資料。

NAS RW pilot 先沿用 `native-official-account` 發布支援程式，這時尚未接入 RW。完成 [NAS RW](../MCP.md#nas-受控寫入分階段預設停用) 的單表 migration、憑證交付、身分授權、主 Bastion relay 與隔離 ACL 檢查後，更新已驗收 `AI_NATIVE_OFFICIAL_BASE`。提供受保護 environment secret `AI_NAS_RW_BINDING`，JSON 精確欄位 `clientId`、`principalId`、`scope`、`relay`、`versions`。`scope` 只接受原隔離驗收子樹的既核對 SHA-256；`relay` 為主 Bastion 的 private IPv4，`versions` 只含 `password`、`server-ca`、`client-cert`、`client-key`、`database-url`、`data-key` 六筆固定的 32 位十六進位版本，均位於 `hhc-ai-nas-kv`。`native-official-nas-rw` 預覽只顯示摘要和預期資源變更，核准 SHA-256 後才配置 account。所有其他正式 native 更新須保留已驗收 RW projection，不能在 chat、inference 或 document worker 掛用此身分或憑證。回復時先 `native-official-nas-rw-rollback`，核對關閉 RW 工具及原 RO，再待舊 revisions 皆 inactive 執行 `native-official-nas-rw-cleanup`；保留 `AI_NAS_RW_BINDING` 直到清理完成並驗收。此流程不建表、不建立 Key Vault 秘密、不取得任何實際憑證、不改 NAS 或 Tailscale；那些步驟分開審查。離線回歸使用 `python3 -B infra/test_native_rollout.py`。

週報階段使用同一份受保護的 `AI_NATIVE_OFFICIAL_BASE`。可另加第四欄 `documents` 記錄當前 `document-worker` 的已驗收映像 SHA-256；原三欄格式仍使用原固定文件映像。文件映像 pin 與列印開關彼此獨立。依 [原始週報交付](../MCP.md#原-telegram-weekly-reader-已發布週報查詢) 驗收快照及 Bastion 唯一檔案設定後，才將核准的 NAS 絕對路徑設定至受保護 `AI_WEEKLY_NAS_PATH` 並進行預覽。預覽只更新要使用的 account、document-worker 摘要及 `HHC_WEEKLY_READ_ENABLED=true`、`HHC_WEEKLY_NAS_PATH` 兩項設定；保留列印是否已啟用、原生聊天功能設定、推論及所有綁定。驗查實際活動修訂、版本和來源後更新 `AI_NATIVE_OFFICIAL_BASE.account` 與 `.documents`。回復使用當前基準及相同核准路徑，移除兩項週報設定以停用，保留現行映像、列印與資料。其餘原生階段會依相同受保護路徑核對完整週報設定並原樣保留，不印出路徑。缺少實際資料來源或中繼驗收時不得依這個預覽啟用。

MCP 設定四步沿用 `AI_MCP_CONFIG_DESIRED` 及 [共用 MCP 設定更新及 Canva](#共用-mcp-設定更新及-canva) 的固定版本和更新順序。新的設定可重用同一份成功的目前 main 發布收據，無須再次發布程式映像。各階段先唯讀預覽，核准精確 SHA-256 後由受保護的發布流程執行，核對兩個 App、有效修訂版、所有未變更的設定及預期變更。

純映像發布先預覽並驗收 `native-official-inference-refresh`，更新 `AI_NATIVE_OFFICIAL_BASE.inference` 至已核對的新摘要，再預覽與驗收 `native-official-account`。不切換功能開關。Account 新版本驗收後更新 `AI_NATIVE_OFFICIAL_BASE.account`；回復時先恢復更新前的基準值。MCP 設定驗收及清理完成後更新 `AI_MCP_VERSION_PINS`；回復時沿用原始和欲切換兩份版本清單。Canva 需先收到本人完成 MFA 後產生的應用程式憑證，確認獨立 Key Vault 版本及既有 MCP 身分的單項讀權。未完成此步維持 Google Drive、OneDrive 的 catalog 和現行授權。新原生目錄項可省略 Skill；如需退回初次 OIDC 切換前的舊模式，先回復相容的舊 catalog 和程式版本。

### 原生列印校樣

使用 native-official-print-preview 審核同次發布的 account、document-worker 及 WEBUI_MCP_PRINT_PREVIEW=true。預覽與核准時保持相同 AI_NATIVE_OFFICIAL_BASE，inference、account、chat 為必填，已換過文件映像時另填 documents。此摘要與列印開關彼此獨立。此階段拒絕送印中繼設定。套用後若需其他獨立更新，保留已核對的 account、inference、chat 並以 documents 指定已啟用的文件映像摘要。回復用原始基準及同一份發布收據執行 native-official-print-preview-rollback，先預覽。無資料庫、網路、Windows 派工或正式 Skill 變更。

### 正式送印的獨立審核

預設停用。實物、紙盤、四面頁序與對折、專用通道、原生 Linux 驗收都完成後，才可另案審查 render_c.py 的 ACCEPTED。未核准時中繼拒絕啟動，受保護流程也拒絕套用送印啟用。禁止拿既有實測收據補送。

1. 提供獨立 UAMI `hhc-ai-api-webui-print`，資源群組 hhc-ai-api。僅對 hhc-ai-nas-kv 內 hhc-print-relay-server-ca、hhc-print-relay-client-cert 與 hhc-print-relay-client-key 各授 Key Vault Secrets User。部署身分僅需核准的身分指派權。私鑰不經 Git、工作流程或日誌。
2. 受保護的 AI_PRINT_RELAY_BINDING 只含 clientId、principalId、versions、relay、profile。versions 限 server-ca、client-cert、client-key 各自固定的 32 位小寫十六進位版本。relay 是審核過的 Bastion 私網 IPv4。profile 為 64 位小寫十六進位的轉換器與固定設備摘要。此值、位址與金鑰不寫入版本庫。
3. 以目前四鍵 AI_NATIVE_OFFICIAL_BASE、已啟用校樣與上述綁定預覽 native-official-print-delivery。只在既有 WebUI 增加專用 identity（lifecycle None）及三個版本參照。只有 account 掛載 /run/secrets/print-relay，增加 PRINT_RELAY_IP 和 PRINT_C_PROFILE。既有映像、NAS、worker 和其他設定不變。檢視摘要後才准個別套用。其他更新保留有效綁定。
4. 回復先預覽 native-official-print-delivery-rollback，移除列印環境與掛載，保留校樣。確認舊版已退場後，以 native-official-print-delivery-cleanup 另行預覽並清理專用參照和身分指派。兩步都要審核，保留收據資料庫。校樣回復排在清理之後。

[四層轉送範本](../printing/stream.conf.in) 限私有來源，禁止重試和 TLS 終止。Bastion 經 Tailscale 只到指定 HHC-Drive 15446。伺服器 SAN print-relay.internal，account 專用 client CN hhc-print，掛載 server-ca.pem、client.pem、client.key。中繼另驗 client DER SHA-256 與 Bastion 來源。僅允許固定印表機 TCP 80 的匿名狀態 GET 及 TCP 9100 的一次性傳送。15445 與既有 NAS 路徑不變。

[原生服務範本](../printing/hhc-print.service) 不會由上述流程安裝。先核實主機支援 systemd、Tailscale 本機介面、Python 3.11+、libseccomp 與 x86_64 Ghostscript 10.02.1，缺一即停。以不可由服務寫入的 /usr/local/libexec/hhc-print 放置 relay.py 和 render_c.py。/etc/hhc-print 只供服務讀取 client-ca.pem、server.pem、server.key 及受保護 relay.env。PRINT_BIND 與 PRINT_BASTION 分別是兩端 Tailscale IPv4，PRINT_DEVICE 固定單機區網 IPv4，PRINT_CLIENT_SHA256 與 PRINT_C_PROFILE 必須符合核准摘要。收據只留在 /var/lib/hhc-print。不得掛載 NAS 資料夾或共用其他服務的身分。預覽及合成測試一律不用真實設備。

## 原生 Windows 列印工作機

各階段均用已合併 main 的同一份 publication 收據。使用四個已驗收映像摘要 inference、account、chat、documents 作為 AI_NATIVE_OFFICIAL_BASE，保留 NAS、週報、模型及既有校樣。每階段先留空 reviewed 預覽，檢閱完整差異並取得該範圍核准，再以完全相同輸入和摘要套用。更新基準前保存原四鍵，回復用該階段舊基準及同一收據。

1. native-official-print-worker-migrate 重用 usage_release.migration 及既有手動 Job，僅覆寫一次執行，拒絕重播。先核對當前 schema 與原版一致。新增 ai_worker_job.print_until bigint NOT NULL DEFAULT 0，舊音訊值為零，不增權、不改舊索引。保留相容欄位，回復時不刪資料。
2. native-official-print-worker-inference 必須帶前項成功的 migration_execution 並驗證相同映像及 Job。僅更新 inference。新版 readyz 要求新欄位，切勿跳過遷移。驗收健康與原音訊派工，再更新 inference 基準。回復用 native-official-inference-refresh-rollback。
3. native-official-print-worker 僅更新 account 和 document-worker 映像，要求先前已啟用 WEBUI_MCP_PRINT_PREVIEW，拒絕已掛載的 Linux 中繼。核對舊校樣、A3 單雙面、User/Admin、無送印工具、音訊仍限 admin，更新 account 和 documents 基準。回復用 native-official-print-worker-rollback。
4. 到此保持關閉。另行核准 Windows 安裝及實機驗收後，依 [工作機說明](../worker/README.md) 核對兩端摘要。只有額外審查 native-official-print-worker-enable 才能將保護變數 AI_WORKER_PRINT_PROFILE 注入 account 的 HHC_WORKER_PRINT_PROFILE。此階段只改該一項，不更新映像。啟用前確認實機僅有一個可取件的 account 副本、正確排程和既有身分。停用先做 native-official-print-worker-enable-rollback，停收新工作、確認未結工作及本機收據後再依序回復 Windows、應用與推論。保留資料表、未知收據和原校樣。

啟用和停用階段預設要求 inference 與 account 同為本次發布的 API 映像。文件處理已整併時，另外只接受 `PRINT_INTEGRATED_PAIR` 固定的既有組合。推論端取自 [#65 發布收據](https://github.com/HallelujahHomeChurch/hhc-ai-api/actions/runs/52571118496)，帳戶端取自 [#67 發布收據](https://github.com/HallelujahHomeChurch/hhc-ai-api/actions/runs/52685450037)。兩版的 worker_jobs.go、worker_store.go、worker_print.go、native_print.go、native_mcp_oidc.go、schema.sql 相同。仍需核對原服務實際映像、應用基準、現行 main 發布收據和預覽摘要。只變更 account 的列印設定摘要，保持推論、聊天、文件處理及資源配置不動。其他組合需另審。此配對不適用於映像切換。

### 文件處理整併

`native-official-documents` 只更新既有 WebUI account（AI API MCP 執行端）映像，把文件轉換和發佈週報解析改為按需啟動的隔離 Python 子程序，移除 `document-worker`。子程序不繼承應用程式環境，不監聽網路，單次限 15 秒、單工，沿用轉換器的 seccomp 和 CPU／記憶體上限。account 使用 0.5 vCPU／1 GiB，整體 WebUI 由 2.25 vCPU／4.5 GiB 降為 2 vCPU／4 GiB。推論容器、官方 WebUI、OIDC、既有資料、NAS、模型與額度均維持已驗證的設定。

以目前四欄 `AI_NATIVE_OFFICIAL_BASE` 和同一 main 的成功發布收據進行預覽，核對差異僅為 account 的映像與資源及移除 document-worker。若失敗，沿用同一份舊基準與收據，使用 `native-official-documents-rollback` 還原原三容器配置。正式驗收後把 account 摘要更新至新值，保留舊 documents 摘要供歷史回復並新增 `"documents_integrated": true`；後續官方發布階段使用兩容器配置。既有歷史 bootstrap Bicep 和文件映像仍保留供舊部署、測試和回復使用。

### WebUI 資源收斂

`native-official-resources` 僅在已整併文件處理的兩容器正式版本使用。account 與 chat 各調整為 0.25 vCPU／0.5 GiB，整體 0.5 vCPU／1 GiB，兩份既有映像、設定、身分、掛載與推論服務固定。CI 以相同 CPU、記憶體上限及禁用 swap 驗證文件處理、兩份接近 8 MiB 的 MCP 文件、兩份並行 25 MiB 附件、四個並行小檔與十份附件，維持原格式及檔案上限。

使用同一份整併後但尚未縮減的基準及本次核准發布收據進行預覽、驗收。若失敗，用 `native-official-resources-rollback` 恢復 2 vCPU／4 GiB。通過後保留四個映像基準以及 `documents_integrated: true`，另設定 `compact_resources: true`，後續官方階段核對並維持低配資源。

### 官方 WebUI 安全映像更新

`native-official-chat-refresh` 以已成功的 main 發布收據及 `AI_NATIVE_OFFICIAL_BASE` 只更換官方 chat 映像，保留 account、推論、兩容器資源、資料、環境設定、登記身分及掛載。使用同一份舊基準和收據的 `native-official-chat-refresh-rollback` 可回復。正式驗收成功後只更新基準的 `chat` 摘要，保留 `documents_integrated` 和 `compact_resources` 等既有欄位。
