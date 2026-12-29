"""Run only on the ephemeral PostgreSQL service in the isolated image fixture."""
import asyncio
import os
from types import SimpleNamespace as NS
from unittest.mock import AsyncMock, patch

assert os.environ['DATABASE_URL']=='postgresql://webui_fixture@pg-fixture:5432/webui_test'
os.environ['HHC_NATIVE_AUTOMATIONS']='true'

from sqlalchemy import select, text
from open_webui.models.chats import Chat
from open_webui.models.chat_messages import ChatMessage
from open_webui.internal.db import async_engine
try:
    from open_webui import hhc_automations as a
except ImportError:
    import hhc_automations as a

user = NS(id='fixture-a',email='11111111-1111-4111-8111-111111111111@staff.invalid',
          timezone='Asia/Taipei',role='user',archived_at=None)
foreign = NS(id='fixture-b')
data = dict(action=dict(type='prompt',prompt='Find news',model_id='hhc-chat',target=dict(type='chat',new_chat=True)),
            triggers=[dict(type='schedule',rrule='FREQ=DAILY;BYHOUR=12;BYMINUTE=0')])
form = a.AutomationForm(name='Synthetic', data=data, is_active=True)
async def denied(coro):
    try:
        await coro
    except a.HTTPException:
        return
    raise AssertionError('unexpected authorization')


async def test():
    async with async_engine.begin() as conn:
        assert (await conn.execute(text('select current_schema()'))).scalar()=='chat'
        for table in (Chat, ChatMessage, a.Automation, a.AutomationRun):
            await conn.run_sync(lambda c: table.__table__.create(c,checkfirst=True))
    async with a.get_async_db() as db:
        item=await a.create(None,form,user,db)
        id=item['id']
        assert not item['is_active'] and not item['next_run_at'] and not item['meta']
        await denied(a.get_item(id,foreign,db))
        await denied(a.toggle(id,NS(headers={}),foreign,db))
        await denied(a.remove(id,foreign,db))
        await denied(a.edit(id,None,form,foreign,db))
        await denied(a.create(None,form.model_copy(update={'meta':{'grant':{}}}),user,db))
        for changed in [dict(triggers=[{'type':'webhook'}]),
                        dict(action=dict(data['action'],target={'type':'channel'})),
                        dict(action=dict(data['action'],machine={'server_id':'bad'})),
                        dict(action={'type':'code','model_id':'hhc-chat','code':'pass'})]:
            try:
                bad=a.AutomationForm(name='bad',data=data|changed)
            except ValueError:
                continue
            await denied(a.create(None,bad,user,db))
        app = NS(state=NS())
        async def manual(item, owner=user, body=b''):
            request = NS(app=app, body=AsyncMock(return_value=body), headers={
                'X-HHC-Automation-Version':item['revision'], 'X-HHC-Automation-Mode':'run'})
            return await a.run_now(id, request, owner, db)
        await denied(manual(item))

        async def enable(item, due=True):
            req=NS(headers={'X-HHC-Automation-Version':item['revision'],'X-HHC-Automation-Mode':'enable',
                           'X-HHC-Automation-Grant':'user:3','X-HHC-Automation-Web':'yes'})
            updated=await a.toggle(id,req,user,db)
            assert updated['is_active'] and 'authVersion' not in str(updated)
            await denied(a.toggle(id,req,user,db))
            if due:
                await db.execute(a.update(a.Automation).where(a.Automation.id==id).values(next_run_at=1))
            await db.commit()
            return updated
        await enable(item)
        jobs=await asyncio.gather(a.claim(),a.claim())
        assert jobs.count(None)==1
        job=next(j for j in jobs if j)
        db.expire_all()
        item=await a.edit(id,None,form,user,db)
        assert not item['is_active']
        await denied(a.current(db,*job))
        await enable(item)
        job=await a.claim()
        key='fake'
        a.TICKETS[key]=(a.time.monotonic()+5,job,'/automation/check','digest')
        req=NS(headers={a.HEADER:key})
        db.expire_all()
        proof=await a.inspect_stage(req,db)
        assert proof['authVersion']==3 and proof['userId']==user.email.split('@')[0]
        await denied(a.inspect_stage(req,db))
        await db.commit()
        await a.finish(job,revoked=True)
        db.expire_all()
        item=await a.get_item(id,user,db)
        assert not item['is_active']
        await enable(item)
        job=await a.claim()
        lease_row=await db.get(a.Automation,id,populate_existing=True)
        lease_row.meta=lease_row.meta | {'lease':1}
        await db.commit()
        assert await a.claim() is None
        db.expire_all()
        item=await a.get_item(id,user,db)
        assert not item['is_active']
        await enable(item)
        job=await a.claim()
        from open_webui.routers import retrieval
        from open_webui.utils import access_control
        with patch.object(a.Config,'get',AsyncMock(side_effect=[True,'duckduckgo',{}])), \
             patch.object(access_control,'has_permission',AsyncMock(return_value=True)), \
             patch.object(retrieval,'search_web',AsyncMock(return_value=[])) as search, \
             patch.object(a,'stage',AsyncMock(side_effect=[None,{'tool_calls':[{'type':'function',
                   'function':{'name':'search_web','arguments':'{"query":"test"}'}}]},None,{'content':'ok'},None])) as stage:
            assert await a.evaluate(NS(),job)=='ok'
            assert stage.await_count==5 and search.await_count==1
        with patch.object(a.Chats,'require_chat_creation_permission',AsyncMock()):
            await a.finish(job,'ok')
        db.expire_all()
        run=await db.get(a.AutomationRun,job[1])
        assert (await a.get_run(id,job[1],user,db)).id==job[1]
        await denied(a.get_run(id,job[1],foreign,db))
        chat=await db.get(Chat,run.chat_id)
        assert chat.user_id==user.id and not chat.share_id and chat.meta['automation_id']==id
        messages=(await db.scalars(select(ChatMessage).where(ChatMessage.chat_id==run.chat_id))).all()
        assert len(messages)==2 and all(m.user_id==user.id for m in messages)
        assert next(m.content for m in messages if m.role=='assistant')=='ok'
        assert (await a.get_item(id,user,db))['last_run'].status=='success'
        current=await a.get_item(id,user,db)
        due=current['next_run_at']
        await denied(manual(current, foreign))
        await denied(manual(current, body=b'{}'))
        await denied(manual(current | {'revision':'stale'}))
        async def blocked(app,job):
            await release.wait()
            return 'manual'
        release=asyncio.Event()
        with patch.object(a,'evaluate',blocked), patch.object(a.Chats,'require_chat_creation_permission',AsyncMock()):
            assert (await manual(current))['next_run_at']==due
            await denied(manual(current))
            assert await a.claim() is None
            await db.commit()
            release.set()
            await app.state.hhc_schedule_task
        db.expire_all()
        item=await a.get_item(id,user,db)
        assert item['last_run'].status=='success' and item['next_run_at']==due
        with patch.object(a,'evaluate',AsyncMock(side_effect=a.Revoked())):
            await manual(item)
            await app.state.hhc_schedule_task
        db.expire_all()
        assert not (await a.get_item(id,user,db))['is_active']
        await a.remove(id,user,db)
    print('Native scheduler PG: paused write, isolation, replay, concurrent claim, edit, revocation, crash, search and output OK')


if __name__=='__main__':
    with patch.object(a.Config,'get',AsyncMock(return_value=None)), \
         patch.object(a.Users,'get_user_by_id',AsyncMock(return_value=user)), \
         patch.object(a,'check_automations_permission',AsyncMock()):
        asyncio.run(test())
