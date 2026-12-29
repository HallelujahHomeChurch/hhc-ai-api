#!/bin/sh
# No network interface except loopback, no mounts or writable filesystem.
set -eu
worker=$(docker run -d --read-only --network none "${DOCUMENT_TEST_IMAGE:-hhc-ai-documents:check}")
trap 'docker rm -f "$worker" >/dev/null' EXIT
docker exec -i "$worker" python -IB - <<'PY'
import http.client, json, socket, time

for i in range(40):
    try:
        with socket.create_connection(("127.0.0.1", 8084), timeout=1):
            break
    except OSError:
        time.sleep(.25)
else:
    raise ValueError("document worker did not start")

def convert(job,status=200):
    conn=http.client.HTTPConnection("127.0.0.1",8084,timeout=20)
    conn.request("POST","/convert",json.dumps(job))
    response=conn.getresponse()
    assert response.status == status, response.status
    if status==200:
        return json.load(response)
for kind in ("docx","pptx","xlsx","chart"):
    raw=convert({"kind":kind,"text":"name,total\nA,12"})["data"]
    text=convert({"kind":"xlsx" if kind=="chart" else kind,"data":raw})["text"]
    assert "total" in text
convert({"kind":"pdf","data":"bm90IHZhbGlk"},422)
conn=http.client.HTTPConnection("127.0.0.1",8084,timeout=10)
conn.request("POST","/weekly/query",'{"issue":"latest"}',{"Content-Type":"application/json"})
assert conn.getresponse().status==422  # No published snapshot has been delivered.
print("Document worker, loopback conversion and invalid input rejection verified")
PY
