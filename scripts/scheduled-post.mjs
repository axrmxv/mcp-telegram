// Invoke once from cron / Task Scheduler. No background worker or Telegram credentials.
import { readFile, mkdir, writeFile } from 'node:fs/promises'
import { join, resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import { createHash } from 'node:crypto'

function validate(job) {
  const { at, until, revision, request } = job
  const zoned = value => typeof value === 'string' && /(?:Z|[+-]\d\d:\d\d)$/.test(value) && Number.isFinite(Date.parse(value))
  if (!zoned(at) || !zoned(until) || Date.parse(at) >= Date.parse(until) ||
      !Number.isSafeInteger(revision) || revision < 1 ||
      !request?.publication_id || !request.target_chat_id || typeof request.announcement !== 'string') {
    throw Error('invalid_schedule')
  }
}
function hash(data) { return createHash('sha256').update(data).digest('hex') }

export async function publish(request) {
  const url = new URL(process.env.MCP_URL)
  const key = process.env.MCP_WRITE_BEARER_TOKEN || process.env.MCP_BEARER_TOKEN
  const local = ['localhost', '127.0.0.1', '[::1]'].includes(url.hostname)
  if (!key || url.username || url.password || url.search || url.hash || url.pathname !== '/mcp' ||
      !(url.protocol === 'https:' || local && url.protocol === 'http:')) throw Error('invalid_configuration')
  const response = await fetch(url, {
    method: 'POST', redirect: 'error', signal: AbortSignal.timeout(180000),
    headers: {
      Authorization: 'Bearer ' + key, 'MCP-Protocol-Version': '2025-06-18',
      'Content-Type': 'application/json', Accept: 'application/json, text/event-stream'
    },
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call',
      params: { name: 'publish_publication', arguments: request } })
  })
  if (!response.ok) throw Error('check_status')
  const result = (await response.json()).result
  const receipt = result?.structuredContent
  if (result?.isError || receipt?.publication_id !== request.publication_id || !receipt.status) throw Error('check_status')
  return receipt.status
}

// An exclusive claim survives a crash or transport timeout. Never re-send it.
export async function schedule(action, path, send = publish, now = Date.now()) {
  const state = path + '.state'
  if (action === 'cancel') {
    await writeFile(join(state, 'claim'), 'cancelled', { flag: 'wx', mode: 0o600 })
    return 'cancelled'
  }
  const bytes = await readFile(path)
  const job = JSON.parse(bytes)
  validate(job)
  const seal = join(state, 'sha256')
  if (action === 'prepare') {
    await mkdir(state, { mode: 0o700 })
    await writeFile(seal, hash(bytes), { flag: 'wx', mode: 0o600 })
    return 'scheduled'
  }
  if (action !== 'run' || hash(bytes) !== await readFile(seal, 'utf8')) throw Error('schedule_changed')
  if (now < Date.parse(job.at)) return 'early'
  const expired = now >= Date.parse(job.until)
  const claim = join(state, 'claim')
  try {
    await writeFile(claim, expired ? 'expired' : 'check_status', { flag: 'wx', mode: 0o600 })
  } catch (e) {
    if (e.code !== 'EEXIST') throw e
    return (await readFile(claim, 'utf8')) || 'check_status'
  }
  if (expired) return 'expired'
  const status = await send(job.request)
  await writeFile(claim, status, { mode: 0o600 })
  return status
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    const status = await schedule(process.argv[2], process.argv[3])
    console.log(status)
    if (['failed','needs_review','check_status','expired'].includes(status)) process.exitCode = 1
  } catch {
    console.error('Cannot process schedule. Check the job and publication status before retrying.')
    process.exitCode = 1
  }
}
