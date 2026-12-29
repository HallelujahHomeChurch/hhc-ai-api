"""Apply only to the pinned WebUI source. Keep unrelated timer/calendar polling."""
from pathlib import Path
import sys


def patch(root):
    def replace(filename, before, after):
        path = root / filename
        source = path.read_text()
        if source.count(before) != 1:
            raise ValueError('Pinned automation contract changed: '+filename)
        path.write_text(source.replace(before, after))
    replace('main.py', 'app.include_router(automations.router, prefix=',
            'from open_webui import hhc_automations\napp.include_router(hhc_automations.router, prefix=')
    replace('utils/tools.py', 'builtin_functions.extend([manage_automation, list_automations])',
            'pass  # only an interactive owner can create or enable a schedule')
    replace('utils/automations.py', """                    async with get_async_db() as db:
                        batch = await Automations.claim_due(int(time.time_ns()), limit=10, db=db)
                    if batch:
                        log.info('Claimed %s due automation(s)', len(batch))
                    for automation in batch:
                        asyncio.create_task(execute_automation(app, automation, trigger='schedule'))""",
            """                    from open_webui.hhc_automations import poll
                    poll(app)""")
    (root/'hhc_automations.py').write_bytes(Path(__file__).with_name('hhc_automations.py').read_bytes())


if __name__ == '__main__':
    patch(Path(sys.argv[1]))
