import { describe, expect, it } from 'vitest'
import type { FileEntry } from '../../../api/fs'
import { fsPath } from '../../../api/fs'
import { fileSize, permString, previewKind, sortEntries } from './format'
import { cleanPath, copyName, crumbs, isInside, parentPath } from './paths'

const e = (name: string, over: Partial<FileEntry> = {}): FileEntry => ({
  name,
  type: 'file',
  size: 0,
  mode: '0644',
  uid: 0,
  gid: 0,
  mtime: '2026-01-01T00:00:00Z',
  ...over,
})

describe('file browser helpers', () => {
  it('cleans and splits paths', () => {
    expect(cleanPath('/home//knoll/./a/../b/')).toBe('/home/knoll/b')
    expect(cleanPath('/..')).toBe('/')
    expect(parentPath('/home')).toBe('/')
    expect(parentPath('/home/knoll')).toBe('/home')
    expect(crumbs('/home/knoll').map((c) => c.path)).toEqual(['/', '/home', '/home/knoll'])
    expect(isInside('/a/b', '/a')).toBe(true)
    expect(isInside('/ab', '/a')).toBe(false)
    expect(isInside('/x', '/')).toBe(true)
  })

  it('finds a free copy name', () => {
    expect(copyName('a.txt', false, new Set(['a.txt']))).toBe('a copy.txt')
    expect(copyName('a.txt', false, new Set(['a.txt', 'a copy.txt']))).toBe('a copy 2.txt')
    expect(copyName('dir.d', true, new Set())).toBe('dir.d copy')
    expect(copyName('.bashrc', false, new Set())).toBe('.bashrc copy')
  })

  it('formats modes and sizes', () => {
    expect(permString('0755')).toBe('rwxr-xr-x')
    expect(permString('4755')).toBe('rwsr-xr-x')
    expect(permString('1777')).toBe('rwxrwxrwt')
    expect(permString('0644')).toBe('rw-r--r--')
    expect(fileSize(512)).toBe('512 B')
    expect(fileSize(1536)).toBe('1.5 KB')
    expect(fileSize(5 * 1024 ** 3)).toBe('5.0 GB')
    expect(fileSize(300 * 1024 ** 2)).toBe('300 MB')
  })

  it('sorts folders and links to folders first', () => {
    const rows = [e('b', { size: 1 }), e('link', { type: 'link', link_type: 'dir' }), e('a', { size: 9 }), e('dir', { type: 'dir' })]
    expect(sortEntries(rows, { key: 'name', desc: false }).map((r) => r.name)).toEqual(['dir', 'link', 'a', 'b'])
    expect(sortEntries(rows, { key: 'size', desc: true }).map((r) => r.name)).toEqual(['link', 'dir', 'a', 'b'])
    expect(sortEntries([e('f10'), e('f9')], { key: 'name', desc: false }).map((r) => r.name)).toEqual(['f9', 'f10'])
  })

  it('picks a preview kind from the name', () => {
    expect(previewKind('a.PNG')).toBe('image')
    expect(previewKind('doc.pdf')).toBe('pdf')
    expect(previewKind('main.go')).toBe('text')
    expect(previewKind('Makefile')).toBe('text')
    expect(previewKind('blob.bin')).toBe('unknown')
  })

  it('builds endpoint paths with as=root', () => {
    expect(fsPath({ nodeId: 'n 1', denId: 'b1', asRoot: false }, 'fs/list', [['path', '/a b']])).toBe(
      '/api/v1/nodes/n%201/api/v1/dens/b1/fs/list?path=%2Fa+b',
    )
    expect(fsPath({ nodeId: 'n', denId: 'b', asRoot: true }, 'fs/mkdir')).toBe('/api/v1/nodes/n/api/v1/dens/b/fs/mkdir?as=root')
  })
})
