"""Disposable official-runtime fixture: 25 MiB boundary, ten owned files, parser limits.

Run only against a local isolated Open WebUI with FILE_MAX_SIZE=25,
FILE_MAX_COUNT=10, full-context mode and synthetic trusted-header users.
No model request is made and no real file or cloud service is accessed.
"""
from concurrent.futures import ThreadPoolExecutor
import io
import json
import os
import urllib.error
import urllib.request
import uuid
import zipfile

from pypdf import PdfWriter
from pypdf.generic import DecodedStreamObject, DictionaryObject, NameObject


URL = os.environ.get('FIXTURE_URL', 'http://127.0.0.1:8080')
MIB = 1024 * 1024
SIZE = 25 * MIB
ALICE = 'capacity-alice@staff.invalid'
BOB = 'capacity-bob@staff.invalid'
OFFICE = 'application/vnd.openxmlformats-officedocument.wordprocessingml.document'


def call(owner, path, token='', method='GET', body=None, media='application/json', status=200, binary=False):
    headers = {'X-Staff-Email': owner, 'X-Staff-Role': 'user', 'Content-Type': media}
    if token:
        headers['Authorization'] = 'Bearer ' + token
    if isinstance(body, dict):
        body = json.dumps(body).encode()
    req = urllib.request.Request(URL + path, headers=headers, data=body, method=method)
    try:
        with urllib.request.urlopen(req, timeout=100) as res:
            assert res.status == status, (path, res.status, status)
            raw = res.read()
            return raw if binary else json.loads(raw)
    except urllib.error.HTTPError as err:
        assert err.code == status or status == 'denied' and err.code in (401, 403, 404), (path, err.code, status)
        return None


def upload(name, raw, kind, status=200):
    boundary = uuid.uuid4().hex
    form = (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{name}"\r\nContent-Type: {kind}\r\n\r\n'.encode() + raw + f'\r\n--{boundary}--\r\n'.encode())
    return call(ALICE, '/api/v1/files/?process=true&process_in_background=false', a['token'], 'POST', form, 'multipart/form-data; boundary=' + boundary, status)


def pdf(padding=0, oversized_text_stream=False):
    writer = PdfWriter()
    page = writer.add_blank_page(200, 200)
    font = DictionaryObject({NameObject('/Type'): NameObject('/Font'), NameObject('/Subtype'): NameObject('/Type1'), NameObject('/BaseFont'): NameObject('/Helvetica')})
    page[NameObject('/Resources')] = DictionaryObject({NameObject('/Font'): DictionaryObject({NameObject('/F1'): writer._add_object(font)})})
    contents = DecodedStreamObject()
    raw = b'BT /F1 12 Tf 10 80 Td (CapacityFixturePDF) Tj ET'
    contents.set_data(raw + (b' ' * (9 * MIB) if oversized_text_stream else b''))
    page[NameObject('/Contents')] = writer._add_object(contents.flate_encode() if oversized_text_stream else contents)
    if not oversized_text_stream:
        # Unreferenced inert embedded bytes do not become model text. The raw
        # PDF size is large, while the decoded page stream remains small.
        writer.add_attachment('inert-fixture.bin', b'x' * padding)
    out = io.BytesIO()
    writer.write(out)
    return out.getvalue()


def office(padding=0, bomb=False):
    out = io.BytesIO()
    with zipfile.ZipFile(out, 'w', compression=zipfile.ZIP_DEFLATED if bomb else zipfile.ZIP_STORED) as doc:
        doc.writestr('[Content_Types].xml', '<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/><Default Extension="bin" ContentType="application/octet-stream"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>')
        doc.writestr('_rels/.rels', '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>')
        doc.writestr('word/document.xml', '<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>CapacityFixtureDOCX</w:t></w:r></w:p></w:body></w:document>')
        doc.writestr('word/media/inert-fixture.bin', b'x' * padding)
    return out.getvalue()


def exact(builder):
    padding = SIZE - len(builder())
    for _ in range(5):
        raw = builder(padding)
        if len(raw) == SIZE:
            return raw
        padding += SIZE - len(raw)
    raise AssertionError('could not construct precise file-size fixture')


def confirm(row, raw_len, marker):
    fid = row['id']
    path = '/api/v1/files/' + fid
    stored = call(ALICE, path, a['token'])
    assert stored['user_id'] == a['id'] and stored['meta']['size'] == raw_len
    assert stored['data']['status'] == 'completed', (stored['filename'], stored['data']['status'])
    assert marker in stored['data']['content']
    call(BOB, path, b['token'], status='denied')
    call(BOB, path+'/content?attachment=true', b['token'], status='denied')
    call(BOB, path, b['token'], method='DELETE', status='denied')
    return fid


a = call(ALICE, '/api/v1/auths/signin', method='POST', body={'email': '', 'password': ''})
b = call(BOB, '/api/v1/auths/signin', method='POST', body={'email': '', 'password': ''})
assert a['role'] == b['role'] == 'user' and a['id'] != b['id']
config = call(ALICE, '/api/config', a['token'])['file']
assert config['max_size'] == 25 and config['max_count'] == 10 and config['full_context']
print('Native config: 25 MiB per file, 10 selection limit, full context.', flush=True)

def large(fixture):
    filename, build, media, marker = fixture
    raw = exact(build)
    item = upload(filename, raw, media)
    fid = confirm(item, SIZE, marker)
    fetched = call(ALICE, '/api/v1/files/'+fid+'/content?attachment=true', a['token'], binary=True)
    assert fetched == raw
    del fetched
    upload(filename, raw + b'x', media, status=413)
    del raw
    print(filename, 'exact 25 MiB roundtrip and +1 rejection passed.', flush=True)
    return fid


with ThreadPoolExecutor(max_workers=2) as pool:
    ids = list(pool.map(large, [('capacity.pdf', pdf, 'application/pdf', 'CapacityFixturePDF'),
                               ('capacity.docx', office, OFFICE, 'CapacityFixtureDOCX')]))
print('Two concurrent large uploads and extractions passed.', flush=True)


def small(index):
    raw = f'CapacityFixtureText{index}'.encode()
    return confirm(upload(f'capacity-{index}.txt', raw, 'text/plain'), len(raw), raw.decode())


with ThreadPoolExecutor(max_workers=4) as pool:
    ids.extend(pool.map(small, range(8)))
assert len(ids) == len(set(ids)) == 10
assert call(ALICE, '/api/v1/files/user/count', a['token']) == 10
assert call(BOB, '/api/v1/files/user/count', b['token']) == 0
print('Ten distinct owner-only files retained, including four concurrent small uploads.', flush=True)

for filename, raw, media in [('capacity-zip-expansion.docx', office(26*MIB, bomb=True), OFFICE), ('capacity-pdf-expansion.pdf', pdf(oversized_text_stream=True), 'application/pdf')]:
    item = upload(filename, raw, media)
    path = '/api/v1/files/' + item['id']
    stored = call(ALICE, path, a['token'])
    assert stored['data']['status'] == 'failed', (filename, stored['data']['status'])
    call(ALICE, path, a['token'], method='DELETE')
    print(filename, 'extraction bound rejected.', flush=True)

for fid in ids:
    call(ALICE, '/api/v1/files/'+fid, a['token'], method='DELETE')
assert call(ALICE, '/api/v1/files/user/count', a['token']) == 0
print('All synthetic files removed. No model request.', flush=True)
