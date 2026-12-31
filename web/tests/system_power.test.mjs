import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const systemSrc = readFileSync(new URL('../src/system.tsx', import.meta.url), 'utf8')

test('System page exposes confirmed service restart and router reboot modal wired to power APIs', () => {
  assert.match(systemSrc, /export function buildSystemPowerRequest/)
  assert.match(systemSrc, /path:\s*action === 'reboot' \? '\/system\/reboot' : '\/system\/restart'/)
  assert.match(systemSrc, /body:\s*\{\s*confirm:\s*true\s*\}/)
  assert.match(systemSrc, /initialDelayMs:\s*action === 'reboot' \? 15000 : 3000/)
  assert.match(systemSrc, /timeoutMs:\s*action === 'reboot' \? 180000 : 60000/)
  assert.match(systemSrc, /重启面板服务/)
  assert.match(systemSrc, /重启路由器/)
  assert.match(systemSrc, /waitForServerAndReload/)
})
