"""Exercise real native full-image document extraction and owner isolation on fixtures."""
import base64
import io
import json
import os
import sys
import urllib.error
import urllib.request
import uuid

from pypdf import PdfWriter
from pypdf.generic import DecodedStreamObject, DictionaryObject, NameObject

BASE = 'http://127.0.0.1:8080/api/v1'


def call(owner, path, *, token=None, method='GET', body=None, media='application/json', denied=False, png=False):
    headers = {'Content-Type': media, 'X-Staff-Email': owner, 'X-Staff-Role': 'user'}
    if token:
        headers['Authorization'] = 'Bearer ' + token
    if isinstance(body, dict):
        body = json.dumps(body).encode()
    req = urllib.request.Request(BASE + path, body, headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=45) as response:
            assert not denied and response.status == 200
            if png:
                assert response.headers.get_content_type() == 'image/png'
                return response.read()
            return json.load(response)
    except urllib.error.HTTPError as error:
        if not denied or error.code not in (403, 404):
            raise


def make_pdf():
    pdf = PdfWriter()
    page = pdf.add_blank_page(200, 200)
    font = DictionaryObject({NameObject(k): NameObject(v) for k, v in [('/Type', '/Font'), ('/Subtype', '/Type1'), ('/BaseFont', '/Helvetica')]})
    page[NameObject('/Resources')] = DictionaryObject({NameObject('/Font'): DictionaryObject({NameObject('/F1'): font})})
    stream = DecodedStreamObject()
    stream.set_data(b'BT /F1 12 Tf 10 80 Td (PublicFixturePDF) Tj ET')
    page[NameObject('/Contents')] = pdf._add_object(stream)
    data = io.BytesIO()
    pdf.write(data)
    return data.getvalue()


def upload(owner, token, name, kind, raw, *, process=True):
    boundary = uuid.uuid4().hex
    body = (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{name}"\r\nContent-Type: {kind}\r\n\r\n'.encode() + raw + f'\r\n--{boundary}--\r\n'.encode())
    return call(owner, f'/files/?process={str(process).lower()}&process_in_background=false', token=token, method='POST', body=body, media='multipart/form-data; boundary=' + boundary)


alice, bob = 'fixture-alice@staff.invalid', 'fixture-bob@staff.invalid'
a = call(alice, '/auths/signin', method='POST', body={'email': '', 'password': ''})
b = call(bob, '/auths/signin', method='POST', body={'email': '', 'password': ''})
assert a['role'] == b['role'] == 'user'
# Native image attachments skip document processing. One red pixel, encoded
# with Go image/png. Verify the same path used by account's content relay.
pixel = base64.b64decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAAEElEQVR4nGL6z8AACAAA//8DCQECWLbVUAAAAABJRU5ErkJggg==')
picture = upload(alice, a['token'], 'pixel.png', 'image/png', pixel, process=False)
path = '/files/' + picture['id']
content = path + '/content?attachment=true'
stored = call(alice, path, token=a['token'])
for row in (picture, stored):
    assert row['user_id'] == a['id'] and row['filename'] == 'pixel.png'
    assert row['meta']['content_type'] == 'image/png' and row['meta']['size'] == len(pixel)
    assert not (row.get('data') or {}).get('status') and not (row.get('data') or {}).get('content')
assert call(bob, path, token=b['token'], denied=True) is None
assert call(bob, content, token=b['token'], denied=True) is None
assert call(bob, path, token=b['token'], method='DELETE', denied=True) is None
assert call(alice, content, token=a['token'], png=True) == pixel
call(alice, path, token=a['token'], method='DELETE')
assert call(alice, path, token=a['token'], denied=True) is None
assert call(alice, content, token=a['token'], denied=True) is None
if stored.get('path'):
    assert not os.path.exists(stored['path'])
print('Native PNG upload, owner-only bytes, cross-user denial and deletion passed.')

fixtures = json.load(sys.stdin)
media = {
    'docx': 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
    'pptx': 'application/vnd.openxmlformats-officedocument.presentationml.presentation',
    'xlsx': 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
    'pdf': 'application/pdf',
}
fixtures['pdf'] = base64.b64encode(make_pdf()).decode()
for kind, encoded in fixtures.items():
    row = upload(alice, a['token'], 'fixture.' + kind, media[kind], base64.b64decode(encoded))
    file_id = row['id']
    stored = call(alice, '/files/' + file_id, token=a['token'])
    assert stored['user_id'] == a['id'] and stored['data']['status'] == 'completed', kind
    assert 'PublicFixture' in stored['data']['content'], kind
    assert call(bob, '/files/' + file_id, token=b['token'], denied=True) is None
    storage_path = stored.get('path')
    if storage_path:
        assert os.path.isfile(storage_path), kind
    call(alice, '/files/' + file_id, token=a['token'], method='DELETE')
    assert call(alice, '/files/' + file_id, token=a['token'], denied=True) is None
    if storage_path:
        assert not os.path.exists(storage_path), kind
print('Full-image native PDF/DOCX/PPTX/XLSX extraction, owner checks and deletion passed.')
