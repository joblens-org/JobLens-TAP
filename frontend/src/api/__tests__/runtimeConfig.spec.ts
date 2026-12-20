import { describe, it, expect, afterEach } from 'vitest'
import { getApiBaseUrl, DEFAULT_API_BASE_URL } from '@/api/runtimeConfig'

const RUNTIME_KEY = '__JOBLENS_RUNTIME_CONFIG__'

function setRuntimeConfig(value: unknown): void {
  ;(globalThis as Record<string, unknown>)[RUNTIME_KEY] = value
}

afterEach(() => {
  setRuntimeConfig(undefined)
})

describe('getApiBaseUrl', () => {
  it('缺省回退到 Vite base 推导的同源前缀', () => {
    expect(DEFAULT_API_BASE_URL).toBe(`${import.meta.env.BASE_URL.replace(/\/$/, '')}/api/v2`)
    expect(getApiBaseUrl()).toBe(DEFAULT_API_BASE_URL)
  })

  it('优先采用运行时注入的合法基址', () => {
    setRuntimeConfig({ apiBaseUrl: '/joblens/api/v2' })
    expect(getApiBaseUrl()).toBe('/joblens/api/v2')
  })

  it('去除尾部斜杠', () => {
    setRuntimeConfig({ apiBaseUrl: '/joblens/api/v2/' })
    expect(getApiBaseUrl()).toBe('/joblens/api/v2')
  })

  it('保留路径安全字符（!$&()*+,;=:@%~ 与 -）', () => {
    setRuntimeConfig({ apiBaseUrl: '/joblens/api;x=1&y=$a!()*+,:@%~-z' })
    expect(getApiBaseUrl()).toBe('/joblens/api;x=1&y=$a!()*+,:@%~-z')
  })

  const invalidApiBases: Array<[string, string]> = [
    ['协议 URL', 'https://evil.example/api/v2'],
    ['协议相对 URL', '//evil.example/api/v2'],
    ['非斜杠开头', 'joblens/api/v2'],
    ['空串', ''],
    ['内部空白', '/joblens/api v2'],
    ['内部换行', '/joblens\n/api/v2'],
    ['引号注入', '/joblens/api/v2";alert(1);//'],
    ['单引号', "/joblens/api/v2'"],
    ['查询串', '/joblens/api/v2?x=1'],
    ['反斜杠', '\\joblens\\api'],
    ['超长路径', `/${'a'.repeat(200)}`],
  ]

  it.each(invalidApiBases)('拒绝非法基址（%s）并回退缺省', (_label: string, apiBaseUrl: string) => {
    setRuntimeConfig({ apiBaseUrl })
    expect(getApiBaseUrl()).toBe(DEFAULT_API_BASE_URL)
  })

  const invalidConfigs: Array<[string, unknown]> = [
    ['非对象', 'x'],
    ['数字', 42],
    ['null', null],
    ['缺少字段', { other: '/api' }],
    ['字段非字符串', { apiBaseUrl: 42 }],
  ]

  it.each(invalidConfigs)('拒绝非法运行时配置（%s）并回退缺省', (_label: string, value: unknown) => {
    setRuntimeConfig(value)
    expect(getApiBaseUrl()).toBe(DEFAULT_API_BASE_URL)
  })
})
