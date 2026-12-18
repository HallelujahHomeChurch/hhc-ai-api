# 私有服務部署契約

這裡只建置範本與驗證。禁止從開發分支部署。使用同一個受控 Container Apps 環境與私有資料庫網路。共用平台管理資源群組、資料庫、受控身分、網路、DNS 和逐筆祕密授權。發行流程審核不可變映像摘要、固定版本識別、模型、費率、成本上限與回復計畫。不得把實際祕密或參數檔加入版本控制。

1. 先準備獨立資料庫及 TLS 連線。main.bicep 預設只建立手動遷移工作，遷移身分只讀自己的資料庫連線。完成遷移及權限檢查後才允許 activate。推論 App 無外部入口，僅允許同環境 HTTPS。參數 routes 對應 README 的 AI_ROUTES_JSON。各工作分別設定路由和預算前，不接受該項請求。
2. 推論 App 直接使用 LINE 原有兩筆主金鑰與代理的固定版本參照。伺服端與每個消費者的用途憑證版本須一致。核對受控身分有權拉取映像、讀指定版本並呼叫核准的 Azure 帳戶，拒絕無關祕密。私有端點與 DNS 另外驗收。正式切換前以負面測試檢查跨用途及公網存取。
3. webui.bicep 是獨立選配。只用已掃描、經授權鏡像到私有 ACR 的 Open WebUI v0.14.1、Tailscale 與相同提交的身分代理，逐一核准 SHA-256。保留 Open WebUI 品牌。WebUI 使用另一個資料庫和限定該資料庫的登入。停用檔案、外掛、Web 搜尋、自動標題、保存偏好設定與外部模型。預設要求同工使用暫時聊天。管理員仍能存取產品管理面，資料庫須有獨立保存與刪除政策。
4. WebUI App 不設 Azure ingress。使用現有組織尾網，另配只給指定同工 TCP 443 的裝置標籤和最小權限、短效的節點註冊。禁止 Funnel。Tailscale Serve 只代理至本機 8081，WebUI 在本機 8080。檢查 DNS 名稱精確為 hhc-webui.<tailnet>.ts.net。單副本無永久節點狀態，換版須排空並釋放舊節點名稱，再核對新名稱及憑證。未確認前維持關閉。
5. 由 HHC Account 管理者另行核准並建立 confidential 用戶端 hhc-webui，token_delivery 選 browser_cookie，只允許 openid profile，唯一回呼為上述 HTTPS 網址的 /hhc/callback。oidc 參照存放該用戶端祕密。入口驗證一次性 state 及 PKCE S256，僅在記憶體保留短效 access token，忽略 refresh cookie。Account 入口只向瀏覽器發放隨機 Secure、HttpOnly 工作階段識別，最多 15 分鐘，重新啟動後重新登入。WebUI 自己另發本機 JWT 給瀏覽器，入口會移除瀏覽器 Cookie，並用該 Account 工作階段已核對的本機憑證覆寫 Authorization，避免切換帳號時沿用前一人的身分。一般 API 寫入與登出另需同一帳號的 WebUI Bearer，登入及 Socket.IO 短輪詢除外。共用裝置應先關閉舊分頁並使用獨立瀏覽器設定檔，避免共用儲存空間的分頁讀到新帳號資料。不得加入第三方指令碼。停用 Tether 與本機帳號管理。
6. 先在後台指派指定管理員 ai:webui:admin。預設 bootstrap 只接受此明確權限。完成首位管理員驗證，才切換 staff 並按需指派 ai:webui:use。一般帳號、萬用碼及其他助理權限一律不自動取得存取權。除靜態打包資源，每次請求都重查 /me。停權、撤權、角色變更及查詢失敗立即拒絕。禁止自訂身分標頭與跨站寫入。使用 Account UUID 衍生的合成地址，避免將真實信箱送進聊天系統。
7. Open WebUI 這個版本在 trusted header 登入前仍會檢查 ENABLE_PASSWORD_AUTH，因此保留此開關，關閉本機表單及註冊。使用可信入口覆寫身分及角色，禁止繞過入口。停用 WebSocket 升級，驗收短輪詢、登入、登出、角色降級、撤權、私人聊天及無公網暴露。入口以伺服端工作階段逐次比對本機角色，禁止變更本機使用者與上游連線。OPENAI_API_KEYS 僅放無效的佔位字串。只有入口容器的回環代理 8082 持有用途憑證，僅限模型列表及文字對話。
8. 不符合驗收時先停用 WebUI 尾網及 Account 用戶端，撤銷工作階段並保留資料庫。其他消費端各自回復前一組已核准的設定。所有舊副本和工作排空且新路徑驗收後，再撤除 LINE 和 CMS 的舊授權。

參考 [Open WebUI 信任標頭](https://docs.openwebui.com/features/authentication-access/auth/sso/)、[OpenAI 相容介面](https://docs.openwebui.com/getting-started/quick-start/connect-a-provider/starting-with-openai-compatible/)、[Tailscale 容器設定](https://tailscale.com/docs/features/containers/docker/docker-params) 及 [Azure Container Apps 網路](https://learn.microsoft.com/azure/container-apps/ingress-overview)。

## 選配私人文件

省略 documents 時維持原生純文字入口。啟用時需提供儲存帳戶名稱、專用加密金鑰版本、文件處理與掃描的已驗收映像摘要。套用前逐一確認下列事項。

- 平台先完成 documents 和 document-access 計畫，僅允許受控身分在私網操作 documents 容器。hhc-webui-document-key 是獨立的 32 隨機位元組標準 Base64。禁止重用工作階段、模型或其他服務憑證。金鑰更換前先停用新上傳並排空舊資料。清除後才輪替，舊檔無法用新金鑰開啟。
- 使用 documents 和 scanner 作為各自的 Docker 建置內容，在 Linux amd64 原生環境驗證 seccomp、記憶體和唯讀轉檔。ClamAV 需可更新經驗證的病毒碼。超過三日的病毒碼會阻止掃描程序啟動。每次讀檔與存檔前檢查運作中的病毒碼時效並掃描，服務中斷或病毒碼過期時拒讀，保留聊天與刪除。以 sh documents/smoke.sh 驗證兩個映像的回環介面及合成特徵碼，另驗正式病毒碼更新。側車合計需 4 vCPU 與 8 GiB。檢查共享資源、內部回環連線與每一個映像。ACA 同一應用的容器共用身分邊界，不得加入不受信任的容器。
- 啟用後私網登入回到 /hhc/files。用同一帳號的瀏覽器頁籤驗證文字對話與文件切換。以兩名同工測試上傳、修改、另存、下載、移除、過期、交叉存取、撤權和重新登入。使用合成資料與模擬模型驗證，另核對供應商資料處理政策。原生 WebUI 的檔案與任意程式執行仍關閉。
- 每人最多 16 份，每份 8 MiB，單副本執行，24 小時後拒讀並於下次列舉清除，另由 Blob 生命週期非同步刪除。確認沒有歷程版本、備份或軟刪除造成非預期留存。若切換修訂版，先排空舊入口以避免重疊的寫入配額。收回權限後不應再能取回文件。
