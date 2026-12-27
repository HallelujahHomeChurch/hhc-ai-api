# Laptop-audio 主日錄影音訊分檔

第一版只接 `split-sunday-video-to-mp3`。現場先依既有流程選定素材及分段，管理員才可在 ai-chat 確認執行。Worker 不探索資料夾、不做 ASR，不呼叫模型、Telegram 或上傳服務。工作成功只代表本機分檔並驗證，未發布到網站。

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

準備既有分檔程式的 JSON 清單。來源限定本機素材的絕對路徑或清單同目錄中的單一檔名，支援 mp4、mkv、mov、wav、m4a、mp3。日期、講者及謄稿者留在本機，僅 `sourceId` 交給管理員。每份 1 到 200 軌，依序編號，時間以秒計且不能重疊。確認片段均在來源長度內，保留足夠磁碟空間。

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
