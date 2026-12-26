"""Run inside the disposable, network-disabled WebUI verification container."""
import json
import urllib.error
import urllib.request

base = 'http://127.0.0.1:8080/api/v1'
headers = {'Content-Type': 'application/json', 'X-Staff-Email': 'hhc-policy-owner@staff.invalid', 'X-Staff-Role': 'user'}


def call(path, body=None, status=200):
    data = None if body is None else json.dumps(body).encode()
    try:
        with urllib.request.urlopen(urllib.request.Request(base + path, data, headers), timeout=10) as response:
            assert response.status == status
            return json.load(response)
    except urllib.error.HTTPError as error:
        if error.code != status:
            raise


# The first local user may be provisioned as the installation owner.
headers['X-Staff-Email'] = 'install@staff.invalid'
call('/auths/signin', dict(email='', password=''))
headers['X-Staff-Email'] = 'hhc-policy-owner@staff.invalid'
user = call('/auths/signin', dict(email='', password=''))
assert user['role'] == 'user'
headers['Authorization'] = 'Bearer ' + user['token']
key = 'hhc-shared-global-rules'
path = '/skills/id/' + key
call(path, status=404)
entry = dict(id=key, name='HHC · AGENTS.md', is_active=False, access_grants=[])
first = call('/skills/create', dict(entry, files=[dict(path='SKILL.md', content='one')]))
record = call(path)
assert record['user_id'] == user['id'] and record['content'] == 'one'
assert record['is_active'] is False and record['access_grants'] == []
assert record['version_id'] and record['version_id'] == first['version_id']
update = dict(entry, operations=[dict(op='put', path='SKILL.md', content='two')], expected_version_id=first['version_id'])
second = call(path + '/update', update)
assert second['version_id'] != first['version_id'] and call(path)['content'] == 'two'
assert second['version_id'] in {v['id'] for v in call(path + '/history')}
assert call(path + '/history/' + first['version_id'])['snapshot']['content'] == 'one'
