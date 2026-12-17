import assert from 'node:assert/strict'
import {createModelProviders,loadAgentConfig} from './src/agent/providers.ts'
import {tool,Runner,Agent} from '@openai/agents'
import {z} from 'zod'
import {randomUUID} from 'node:crypto'
let count=0,guards=0
const tariff=JSON.stringify({inputMicrosPerMillion:1000000,outputMicrosPerMillion:1000000,cachedInputMicrosPerMillion:1000000,cacheWriteMicrosPerMillion:1000000,cacheWriteLongMicrosPerMillion:1000000})
const config=loadAgentConfig({AGENT_ENABLED:'true',HHC_AI_URL:'https://hhc-ai-api.internal',HHC_AI_LINE_TOKEN:'LINE'.repeat(12),OPENAI_MODEL:'gpt-6.1-terra-2026-10-26',AZURE_OPENAI_DEPLOYMENT:'secondary',OPENAI_TARIFF_JSON:tariff,AZURE_OPENAI_TARIFF_JSON:tariff})
const p=createModelProviders(config,async(url,init)=>{
 assert.equal(url,'https://hhc-ai-api.internal/priv/v1/line/responses')
 assert.match(process.env.FIXTURE_ADDR,/^127\.0\.0\.1:\d+$/)
 const res=await fetch('https://'+process.env.FIXTURE_ADDR+'/priv/v1/line/responses',init)
 if(res.status===409)return res
 assert.equal(res.status,200)
 assert.equal(res.headers.get('x-ai-provider'),++count===1?'azure':'openai')
 return res
})
const runner=new Runner({tracingDisabled:true,modelSettings:{store:false,maxTokens:2048,parallelToolCalls:false,preserveRawUsage:true,retry:{maxRetries:0}}})
const check=tool({name:'check',description:'synthetic',parameters:z.object({}),execute:()=> 'OK'})
const agent=new Agent({name:'synthetic',model:{getResponse:async request=>(await p.shared(request,randomUUID(),async()=>{guards++})).response},tools:[check]})
const r=await runner.run(agent,'test')
assert.equal(r.finalOutput,'OK')
assert.equal(count,2)
assert.equal(guards,1)
await p.close()
