#!/bin/sh
# Synthetic published record only; the worker is offline and read-only.
set -eu
worker=$(docker run -d --read-only --network none "${DOCUMENT_TEST_IMAGE:-hhc-ai-documents:check}")
trap 'docker rm -f "$worker" >/dev/null' EXIT
docker exec -i "$worker" python -IB - <<'PY'
import base64, http.client, json, time, socket

snapshot=base64.b64encode(b'{"version":1,"exported_at":1700000000,"issues":[{"issue":1753,"revision":2,"source":"Fixture.pdf","source_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","page_count":3,"payload":{"summary":"Synthetic published summary","evidence":[{"page":1,"quote":"Synthetic evidence"}],"announcements":[],"sayings":[{"page":2,"quote":"Synthetic verified","status":"verified"},{"page":3,"quote":"Synthetic candidate","status":"candidate"}]},"published":1700000000}]}').decode()

for _ in range(40):
    try:
        with socket.create_connection(("127.0.0.1",8084),timeout=1):
            break
    except OSError:
        time.sleep(.25)
else:
    raise AssertionError("document worker did not start")

def request(payload,status):
    with_connection=http.client.HTTPConnection("127.0.0.1",8084,timeout=10)
    try:
        with_connection.request("POST","/weekly/query",payload,{"Content-Type":"application/json"})
        response=with_connection.getresponse()
        assert response.status==status,response.status
        if status==200:
            assert response.getheader("Cache-Control")=="no-store"
            return json.load(response)
    finally:
        with_connection.close()

def query(issue):
    return json.dumps({"issue":issue,"snapshot":snapshot})

latest=request(query("latest"),200)
assert latest["snapshot_at"]==1700000000
assert latest["record"]["revision"]==2
assert latest["record"]["source"]=="Fixture.pdf"
assert [s["status"] for s in latest["record"]["payload"]["sayings"]]==["verified","candidate"]
assert request(query("1753"),200)==latest
assert request(query("1754"),200)["record"] is None
for invalid in (query("../private"),json.dumps({"issue":"latest","snapshot":snapshot,"path":"/etc/passwd"}),
                '{"issue":"latest","issue":"1753"}', '{"issue":"latest","snapshot":"%%%"}'):
    request(invalid,422)
print("Offline published weekly reader source, citation, status, missing issue and input boundaries verified")
PY
