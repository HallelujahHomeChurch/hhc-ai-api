# Laptop-audio 單次派工

預設只接 `split-sunday-video-to-mp3`。現場先依既有流程選定素材及分段，管理員才可在 ai-chat 確認執行。Worker 不探索資料夾、不做 ASR，不呼叫模型、Telegram 或上傳服務。工作成功只代表本機分檔並驗證，未發布到網站。

## 先核對主機

使用 Laptop-audio 原生 Windows、Python 3.13。以專用低權限帳號讀取已核准的素材、腳本和工具，僅對私有工作目錄授予寫入權。該目錄應位於固定磁碟，避開共用及同步資料夾。限制原始檔和各層目錄的修改權，程式會拒絕 UNC、連結、junction 和其他 reparse point。工作進行時會以 Windows 唯讀共用鎖固定輸入檔與工具，請勿使用尚在錄製或同步的檔案。

由受信任的本機啟動器提供下列環境，不接受遠端指定其他主機、路徑、工具或參數。

| 名稱 | 本機設定 |
|---|---|
| `HHC_WORKER_ROOT` | 已存在的私有工作目錄絕對路徑。每台工作機只使用一個持久目錄 |
| `HHC_WORKER_SCRIPT` | 經核准的 `scripts/media_pipeline.py` 絕對路徑，SHA-256 需符合 `worker.py` 的 PIPELINE |
| `HHC_WORKER_BIN` | 包含受信任的 `ffmpeg.exe` 和 `ffprobe.exe` 的目錄絕對路徑 |
| `HHC_WORKER_TOKEN` | 僅在正式 `run` 程序啟動時由安全儲存區注入的 43 字元專用 Bearer。勿寫入檔案、命令列、系統全域環境或工作排程參數 |

所有範例均從受保護的 `worker` 安裝目錄操作。原生主機驗收前先在開發環境從儲存庫根目錄執行 `python3 -B -m unittest discover -s worker`。這批測試使用合成替身，沒有遠端要求。

原生 Windows 驗收會在獨立暫存目錄執行兩組合成 Python 程序，模擬心跳失敗與工作機程序遭強制終止。兩次都要確認孫程序釋放檔案鎖，再用四秒靜音合成檔與受核准腳本驗證兩軌 MP3 和重播防護。完成後清理測試目錄。不需 token、不連派工端，不會註冊排程或終止其他程序。

```powershell
python -I -B -S -X utf8 native_check.py
```

## 核准本機清單

準備既有分檔程式的 JSON 清單。來源限定本機素材的絕對路徑或清單同目錄中的單一檔名，支援 mp4、mkv、mov、wav、m4a、mp3、mka。日期、講者及謄稿者留在本機，僅 `sourceId` 交給管理員。每份 1 到 200 軌，依序編號，時間以秒計且不能重疊。確認片段均在來源長度內，保留足夠磁碟空間。

```json
{"date":"20990104","source":"silent.wav","tail_seconds":0,"tracks":[{"order":1,"speaker":"TestA","transcriber":"TestB","segments":[{"start":0,"end":2}]}]}
```

```powershell
python -I -B -S -X utf8 worker.py prepare "D:\Approved\manifest.json"
```

`prepare` 不需 token，不送出請求。產生的 64 位十六進位識別碼綁定清單、來源檔、既有 Python 腳本、FFmpeg 及 FFprobe 的版本。修改任一項都需重新核准。這個識別碼不能代替 HHC 權限。在 ai-chat 執行前，由管理員對照本機核准的來源與分段。移除對應的 `<sourceId>.json` 可阻止後續新工作取用，已開始的工作要另外確認。

## 正式連線前需另行放行

確認 Gateway 端點、工作身分、權限與版本一致，先用合成輸入驗收。經核准的排程可每分鐘執行一次，選擇不重疊啟動。只需對 `https://ai.alive.org.tw/hhc/worker/v1/` 下的 `claim` 及 `report` 主動發出 HTTPS POST，不開放入站連線。拒絕重新導向，TLS 使用作業系統信任鏈。

```powershell
python -I -B -S -X utf8 worker.py run
```

每次 `run` 先將自身加入專用的 [Windows Job Object](https://learn.microsoft.com/en-us/windows/win32/procthread/job-objects)。若無法加入就停止，不領工作。分檔程序與 FFmpeg 繼承此限制。分檔期間若心跳失敗，工作機程序立即以代碼 70 退出。正常與異常退出都會由 Windows 關閉唯一控制代碼並終止同組的殘留程序。下次啟動時先補報 `unknown`，收到確認後才可領取新工作。

每次最多領一件工作。開始前需收到 204 確認並重新比對輸入，逾期不開始。約每 30 秒回報心跳。工作最長四小時，心跳超過 120 秒停止。成功必須通過原生 `export`、`validate` 和輸出檔名集合比對。回報僅含工作號、狀態與檔數。

- 成果位於私有工作目錄的 `<jobId>\out`。目錄已存在就停止，不覆寫舊檔或自動上傳。失敗或中斷的目錄可能有部分檔案，不可直接交付。
- `receipts.sqlite` 在執行前記錄工作號及來源識別碼。重啟時未確認的執行狀態改為 `unknown`。同一工作只補送回報，永不重做。斷電或強制結束後應檢查現場有無殘留程序和檔案，先比對伺服器收據再決定後續動作。
- 若最終回報一直未獲 204，停止領新工作。先檢查網路、身分與兩端收據，勿刪除帳本或更換工作目錄來重試。需回復時暫停新派工，核對進行中與未知結果，再停用本機輪詢。

## 原 Weekly publisher 的已發布資料匯出

原生 Windows 唯讀追蹤已核對 `bridge/workflows/church_weekly.py:139–166`。手動發布、手動更正、排程在 `tools/installed.py:119–124,178–181` 皆使用 `Weekly.publish()`。新修訂、`current_issues` 及更正冪等收據都在同一 SQLite 交易提交。普通發布成功、重複同內容以及更正收據重播共有三個 commit 後接入點；失敗及回滾的分支均不匯出。保留現有發布結果與轉送流程，匯出不依賴 Telegram 或排程回覆。

目前只有來源及合成驗收，Windows 原程式、NAS、排程皆尚未修改。正式準備階段在核對原生 Windows 的實際工作機、程式版本及已核准的交付位置後，從本身可追溯的 Code 版產生候選檔案。下列工具只讀來源，不就地更新，亦不執行或匯出實際資料。

```powershell
python -B prepare_weekly_publisher.py --source <original-bridge-workflows-church_weekly.py>
python -B prepare_weekly_publisher.py --source <original-bridge-workflows-church_weekly.py> --output <new-staging-file.py>
```

原完整程式 SHA-256 固定 `f9d24aef68a7a21d871b3f57004c8b95888110589d58f9449fe82b98291d9bbb`，28 行 CRLF 片段長 2,405 bytes、SHA-256 `9f449d61b5ab80658d23d7896aa182535c0991a97fd95f30fce78f6c8910e17c`，候選片段長 3,104 bytes、SHA-256 `e9bd894ad80612cb6a316e3db8b49507da7ad25081014fea64c111f7cc9caf86`。不符即停止，須重新核對原始碼。預覽輸出原始及已編譯語法的候選檔 SHA-256；指定 output 僅允許建立新暫存文件，不覆寫原碼。先核對差異恰為三個 post-commit 呼叫及小型同步函式，再依原 Gateway 維護及版本交付程序，將 [weekly_snapshot.py](../documents/weekly_snapshot.py) 固定版本裝到 `bridge/workflows/weekly_snapshot.py`，最後才切換已核准的 `church_weekly.py` 候選。回復先還原已核對的原程式，再停用或移除新模組。

原發布流程的自動匯出預設關閉；啟用前需另核准以下配置。

| 設定 | 用途 |
|---|---|
| `HHC_WEEKLY_EXPORT_ENABLED` | 明確設定 `true` 才在成功 commit 後匯出。`false` 或省略不讀來源、不建鎖檔、不寫 NAS。 |
| `HHC_WEEKLY_EXPORT_PATH` | 部署固定的 Windows 絕對 SMB 路徑，檔名 `published.json`。不可由聊天或 model 指定；與 Bastion 的已核准 NAS 絕對路徑對應。 |

匯出從原發布 Connection 的 `PRAGMA database_list` 確定本機 SQLite 來源，在原私有資料庫目錄以單一跨程序檔案鎖序列化，再以新唯讀交易讀 `issues JOIN current_issues`。Windows 以 `msvcrt` 單一 byte-range lock，Linux 合成驗收使用 `flock`。鎖檔無資料內容，禁止在運行時刪除。每次在目標相同目錄完成暫存檔寫入及 fsync 後才原子替換；若失敗保留上一份快照，不撤回 SQLite 已發布修訂，只記分類。一次暫時性失敗可再次從鎖內重新讀取當前資料；冪等重送、下次發布或已核准的 [匯出指令](../MCP.md#原-telegram-weekly-reader-已發布週報查詢) 也可補送最新版本。這個 hook 未使用持久 outbox，故工作機若於 commit 後、匯出前停止，須由上述方式補匯出。

發布紀錄原本只向已啟用的 Telegram Gateway 成員提供查詢，可能含教會見證、人名及非公開文字，即使是目前正式修訂也不代表公開網路資料。資料擁有者需先確認目前正式 payload 可開放給此 AI 同工範圍。預覽的候選 NAS 路徑 `/文字事工/AI週報索引/published.json` 須確認實際存在位置、繼承／例外 ACL、publisher 本人可建立暫存及重新命名／替換檔案、唯讀服務帳號只讀檔，以及其他未獲准身分不能直接取得資料。先用隔離的合成 SQLite、空白專屬測試目錄及本人原生 Windows 驗證並行鎖、重送、異常和 SMB 替換；成功及權限核對後才啟用真實資料同步。沒有新的通用資料夾寫權、雲端秘密或 Telegram 依賴。

## 原生 Windows A3 平張，預設關閉

共用既有低權限登入身分、每分鐘排程、HTTPS Bearer、工作根目錄和 SQLite。不要改成服務帳戶。維持音訊限全域管理員，列印則開放已授權的 user 和 admin。每輪最多一件。工作機只使用 claim、report。無檔案伺服器、Telegram 依賴、額外工作台或常駐程式。

1. 使用者透過 NAS 搜尋、原生工具與兩分鐘內的本人表單確認，核對版本、內容、色彩、單雙面、份數及工作號。共用資料表只記識別摘要、期限及狀態。原工作階段與來源選擇僅暫存於原 account 副本。搜尋關閉、撤權、重啟、送至不同副本、文件或期限變更就無法取件。
2. 舊 claim 仍送空物件。新工作機僅在設定 HHC_WORKER_PRINT_PROFILE 時附加 print 摘要，相符才可領取 print-a3-v1。claim 上限 1 KiB，沒有 URL、檔名、密碼或命令。領取後先將工作號及本人文件識別摘要寫入 SQLite。report 的 running 另附 print 欄位，值為本件 sourceId。伺服器重驗原始檔案與帳戶，只允許 claimed 轉 running 一次。成功回傳原 PDF、Content-Length 和 X-Job。工作機核對 8 MiB 上限與 SHA-256。
3. Windows PowerShell 5.1 由本機已核對的 print_a3.ps1 讀取私有 stdin，Windows.Data.Pdf 在記憶體逐頁渲染為約 150 dpi，最多 12 頁控制記憶體。固定 A3 橫向等倍輸出，邊緣可能被裁切。以全新 PrintTicket 驗證七項需求、指定佇列及 TCP/IP 目的地、原廠驅動、設備、唯一可用 A3 白色薄紙盤與期限。拒絕省電、紙盤異常、票據改值，絕不改用預設印表機。僅一次 Write，沒有自動重試、改盤或 Linux 備援。Windows 列印系統接手後可能自行管理佇列，不能保證實際出紙次數。
4. 內部 completed/1 對外為 spooled，須另核對實體成品。成功後可另做全新確認。中斷只補報收據。unknown 以本人和同一 PDF 阻擋新工作，換顏色、雙面、handle 或工作號仍阻擋。帳本保留供人工查核，沒有自動解鎖。

### 啟用前的必要證據

不得把公開 PrintTicket 通過當作完成機械驗收。應先人工驗證同一工作機登入身分允許代理列印、既有佇列與驅動版本配對、指定 3 號盤缺紙不換盤、尺寸替換停止提示、紙種不符停止、無折無釘無打孔、Windows 自動管理預設印表機不造成異動。任何現值不明、異動或失效都維持關閉。設備公開狀態無法證明這些政策，每件執行時也無法偵測所有設定漂移。現場驗收必須另行核准。舊測試授權不得重用。

核准後才在受保護的安裝目錄備妥 print-a3.json，禁止提交實機值。HHC_WORKER_PRINT_PROFILE 為該檔精確位元組 SHA-256 小寫十六進位，兩端須一致。欄位為 host（電腦名）、queue（核准的本機佇列名）、ip、mac（小寫連字號分隔）、driver（DriverPath 檔案 SHA-256）、script（已審 PowerShell 檔 SHA-256）、acceptance（含上述人工核對的驗收紀錄 SHA-256）、validUntil（UTC 秒）及 modes（已逐項驗收的 a3:color、a3:mono、a3_short:color、a3_short:mono 子集）。不放帳密。未提供此檔及摘要時不可自動建立。先驗證啟動器與 worker.py 原 SHA-256 及無視窗旗標，保留原音訊工具、工作帳本、目錄 ACL 與執行身分。回復移除列印能力前先停止接單及核對未結工作，保留原帳本。

未提供 `lpr` 時只接受 RAW 9100。若既有本機佇列使用 LPR，另在同一份受保護設定加上 `lpr` 物件，僅含 `queue`（LPR 目的佇列，區分大小寫）及 `byteCount`（布林）。由 [Win32_TCPIPPrinterPort](https://learn.microsoft.com/en-us/windows/win32/cimwin32prov/win32-tcpipprinterport) 核對既有連接埠。此時只接受 LPR 515 與兩欄精確相符，不會改埠、開 socket 送資料或跨協定重試。用 Get-PrinterDriver 確認原廠 DriverVersion 7.0.8.3，再以名稱、驅動模型主版本和平台核對唯一的 [Win32_PrinterDriver](https://learn.microsoft.com/en-us/windows/win32/cimwin32prov/win32-printerdriver) 記錄。只取該筆的本機 DriverPath 核對 UNIDRV.DLL 摘要。該 DLL 可能由多個驅動共用，不可只比對檔案。

離線只執行 Python unittest 和 pwsh -NoProfile -NonInteractive -File worker/test_print.ps1。後者只測合成連接埠、紙盤與 XML，不呼叫 Windows 佇列、Writer 或網路。正式發布順序見 [受保護發布](../infra/README.md#原生-windows-列印工作機)。
