#!/bin/sh
# Offline cross-container contract check. The scanner only sees a synthetic
# signature database. Production age and format checks are separate Go tests.
set -eu
scan=$(docker run -d --network none --read-only --tmpfs /tmp:uid=100,gid=101,size=64m --entrypoint sh hhc-clamd:check -ec '
  mkdir /tmp/fixture
  echo "HHC.Fixture:0:*:4848432d7363616e2d66697874757265" >/tmp/fixture/test.ndb
  sed -e "/^FailIfCvdOlderThan /d" -e "s|^DatabaseDirectory .*|DatabaseDirectory /tmp/fixture|" /etc/clamav/desk.conf >/tmp/offline.conf
  exec clamd --config-file=/tmp/offline.conf --foreground
')
trap 'docker rm -f "$scan" >/dev/null' EXIT
worker=$(docker run -d --read-only --network "container:$scan" hhc-ai-documents:check)
trap 'docker rm -f "$worker" "$scan" >/dev/null' EXIT
docker exec -i "$worker" python -IB - <<'PY'
import base64, http.client, json, socket, struct, time

def scan(data):
    with socket.create_connection(("127.0.0.1", 3310), timeout=4) as sock:
        sock.sendall(b"zINSTREAM\0"+struct.pack(">I",len(data))+data+bytes(4))
        return sock.makefile("rb").read(256)

for i in range(40):
    try:
        if scan(b"hello")==b"stream: OK\0":
            break
    except OSError:
        pass
    time.sleep(.25)
else:
    raise ValueError("scan did not start")
assert b" FOUND" in scan(b"HHC-scan-fixture")
def convert(job,status=200):
    conn=http.client.HTTPConnection("127.0.0.1",8084,timeout=20)
    conn.request("POST","/convert",json.dumps(job))
    response=conn.getresponse()
    assert response.status == status, response.status
    if status==200:
        return json.load(response)
for kind in ("docx","pptx","xlsx","chart"):
    raw=convert({"kind":kind,"text":"name,total\nA,12"})["data"]
    assert scan(base64.b64decode(raw))==b"stream: OK\0"
    text=convert({"kind":"xlsx" if kind=="chart" else kind,"data":raw})["text"]
    assert "total" in text
convert({"kind":"pdf","data":"bm90IHZhbGlk"},422)
print("Document worker, loopback scanner and synthetic signature verified")
PY
