#!/bin/sh
# Synthetic published record only; the worker is offline and read-only.
set -eu
stage=$(mktemp -d)
worker=''
trap 'if [ -n "$worker" ]; then docker rm -f "$worker" >/dev/null; fi; rm -r "$stage"' EXIT
cat > "$stage/published.json" <<'JSON'
{"version":1,"exported_at":1700000000,"issues":[{"issue":1753,"revision":2,"source":"Fixture.pdf","source_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","page_count":3,"payload":{"summary":"Synthetic published summary","evidence":[{"page":1,"quote":"Synthetic evidence"}],"announcements":[],"sayings":[{"page":2,"quote":"Synthetic verified","status":"verified"},{"page":3,"quote":"Synthetic candidate","status":"candidate"}]},"published":1700000000}]}
JSON
chmod 644 "$stage/published.json"
worker=$(docker run -d --read-only --network none -v "$stage/published.json:/run/hhc-weekly/published.json:ro" "${DOCUMENT_TEST_IMAGE:-hhc-ai-documents:check}")
docker exec -i "$worker" python -IB - <<'PY'
import http.client, json, time, socket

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

latest=request('{"issue":"latest"}',200)
assert latest["snapshot_at"]==1700000000
assert latest["record"]["revision"]==2
assert latest["record"]["source"]=="Fixture.pdf"
assert [s["status"] for s in latest["record"]["payload"]["sayings"]]==["verified","candidate"]
assert request('{"issue":"1753"}',200)==latest
assert request('{"issue":"1754"}',200)["record"] is None
for invalid in ('{"issue":"../private"}','{"issue":"latest","path":"/etc/passwd"}',
                '{"issue":"latest","issue":"1753"}'):
    request(invalid,422)
print("Offline published weekly reader source, citation, status, missing issue and input boundaries verified")
PY
