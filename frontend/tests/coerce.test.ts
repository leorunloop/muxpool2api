import { describe, expect, it } from 'vitest'
import {
  asBoolOr,
  asCoercedNumber,
  asCoercedNumberOrNull,
  asLooseText,
  asNumberFromInput,
  asNumberOrNull,
  asRawTextList,
  asRecord,
  asRows,
  asStrictBool,
  asStringOrNull,
  asTextOrNumber,
  asTrimmedText,
  asTrimmedTextList,
} from '@/lib/coerce'

describe('空值族', () => {
  it('记录与列表只认对应类型', () => {
    expect(asRecord({ a: 1 })).toEqual({ a: 1 })
    expect(asRecord(null)).toEqual({})
    expect(asRecord([])).toEqual({})
    expect(asRecord('x')).toEqual({})
    expect(asRows([1, 2])).toEqual([1, 2])
    expect(asRows({ a: 1 })).toEqual([])
  })

  it('字符串变体区分空串、空白与数字', () => {
    expect(asTrimmedText('  hi ')).toBe('hi')
    expect(asTrimmedText('   ', 'fb')).toBe('fb')
    expect(asLooseText(' a ')).toBe(' a ')
    expect(asLooseText('', 'fb')).toBe('fb')
    expect(asStringOrNull('  a ')).toBe('a')
    expect(asStringOrNull('   ')).toBeNull()
    expect(asStringOrNull(42)).toBe('42')
    expect(asStringOrNull(true)).toBeNull()
    expect(asTextOrNumber(7, 'fb')).toBe('7')
    expect(asTextOrNumber(null, 'fb')).toBe('fb')
  })
})

describe('数字族', () => {
  it('输入型数值：空串与坏值回退', () => {
    expect(asNumberFromInput(' 12 ')).toBe(12)
    expect(asNumberFromInput('')).toBe(0)
    expect(asNumberFromInput('abc', -1)).toBe(-1)
    expect(asCoercedNumber('3')).toBe(3)
    expect(asCoercedNumber('abc')).toBe(0)
  })

  it('可空数值：空白串不再被当成 0', () => {
    expect(asNumberOrNull('   ')).toBeNull()
    expect(asNumberOrNull('')).toBeNull()
    expect(asNumberOrNull(null)).toBeNull()
    expect(asNumberOrNull('12.5')).toBe(12.5)
    expect(asNumberOrNull(0)).toBe(0)
    expect(asNumberOrNull('abc')).toBeNull()
    expect(asCoercedNumberOrNull('   ')).toBeNull()
    expect(asCoercedNumberOrNull('7')).toBe(7)
  })
})

describe('布尔族', () => {
  it('严格布尔只认 true，宽松布尔按默认值回退', () => {
    expect(asStrictBool(true)).toBe(true)
    expect(asStrictBool('true')).toBe(false)
    expect(asStrictBool(1)).toBe(false)
    expect(asBoolOr(undefined, true)).toBe(true)
    expect(asBoolOr(false, true)).toBe(false)
  })
})

describe('列表族', () => {
  it('trim 列表丢空白项，原始列表只丢空串', () => {
    expect(asTrimmedTextList([' a ', '  ', 3, 'b'])).toEqual(['a', 'b'])
    expect(asTrimmedTextList('a')).toEqual([])
    expect(asRawTextList([' a ', '', 3])).toEqual([' a '])
    expect(asRawTextList(null)).toEqual([])
  })
})
