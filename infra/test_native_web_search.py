"""Exercise the installed upstream full-image search dependency without Internet access."""
from unittest.mock import patch

from open_webui.config import ENABLE_LOCAL_WEB_FETCH, VECTOR_DB
from open_webui.env import USE_SLIM
from open_webui.retrieval.web.duckduckgo import search_duckduckgo
from open_webui.retrieval.web.utils import validate_url

assert not USE_SLIM and VECTOR_DB == 'pgvector' and not ENABLE_LOCAL_WEB_FETCH

with patch('ddgs.DDGS') as ddgs:
    search = ddgs.return_value.__enter__.return_value
    search.text.return_value = [dict(href='https://example.org/public', title='Fixture', body='Public snippet')]
    result = search_duckduckgo('public fixture', 3, concurrent_requests=1, backend='duckduckgo')
    search.text.assert_called_once_with('public fixture', safesearch='moderate', max_results=3, backend='duckduckgo')
    assert [(item.link, item.title, item.snippet) for item in result] == [
        ('https://example.org/public', 'Fixture', 'Public snippet')
    ]

for destination in ('127.0.0.1', '10.1.2.3', '169.254.169.254', '168.63.129.16', '100.64.0.1', '[::1]', '[fc00::1]'):
    try:
        validate_url(f'http://{destination}/')
    except ValueError:
        continue
    raise AssertionError(f'Web fetch accepted a private or infrastructure address: {destination}')
