import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { t } from '../src/i18n.ts'

test('WAN stats cards disclose that counters are external-only', () => {
  assert.equal(t.wanScopeNote, '仅统计 WAN 口进出的外网流量，不含局域网互传；含路由器本机流量')
  const src = readFileSync(new URL('../src/traffic.tsx', import.meta.url), 'utf8')
  const uses = src.match(/\{t\.wanScopeNote\}/g) ?? []
  assert.equal(uses.length, 2, 'single-WAN and dual-WAN cards each render the scope note')
})
