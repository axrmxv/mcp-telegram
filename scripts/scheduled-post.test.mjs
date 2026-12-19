import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, writeFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { schedule } from './scheduled-post.mjs'

test('scheduled jobs preserve route, deadline and a durable claim', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'post-'))
  t.after(() => rm(dir, {recursive:true, force:true}))
  const job = { at: '2030-01-01T10:00:00+03:00', until: '2030-01-01T10:05:00+03:00', revision: 1,
    request: { publication_id: 'p1', target_chat_id: 'chat:5', announcement: 'demo' } }
  const now = Date.parse('2030-01-01T07:01:00Z')
  for (const mode of ['cancel', 'late', 'changed', 'lost', 'ok']) {
    const path = join(dir, mode)
    await writeFile(path, JSON.stringify(job))
    assert.equal(await schedule('prepare', path), 'scheduled')
    let calls = 0
    const send = async request => {
      assert.deepEqual(request, job.request)
      calls++
      if (mode === 'lost') throw Error('lost')
      return 'awaiting_approval'
    }
    const run = () => schedule('run', path, send, now)
    assert.equal(await schedule('run', path, send, now - 90000), 'early')
    if (mode === 'cancel') await schedule('cancel', path)
    if (mode === 'late') assert.equal(await schedule('run', path, send, now + 300000), 'expired')
    if (mode === 'changed') {
      await writeFile(path, JSON.stringify({...job,revision:2}))
      await assert.rejects(run, /schedule_changed/)
    } else {
      if (mode === 'lost') await assert.rejects(run, /lost/)
      await Promise.all([run(), run()])
      assert.equal(await run(), {ok:'awaiting_approval',cancel:'cancelled',lost:'check_status',late:'expired'}[mode])
    }
    assert.equal(calls, ['ok','lost'].includes(mode) ? 1 : 0)
  }
})
