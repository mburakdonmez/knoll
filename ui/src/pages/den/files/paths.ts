// Absolute POSIX paths inside a den.

export const HOME = '/home/knoll'

/** Cleans a typed path: one slash between parts, no trailing slash, "." and ".." resolved. */
export function cleanPath(raw: string): string {
  const out: string[] = []
  for (const part of raw.split('/')) {
    if (!part || part === '.') continue
    if (part === '..') out.pop()
    else out.push(part)
  }
  return `/${out.join('/')}`
}

export function joinPath(dir: string, name: string): string {
  return cleanPath(`${dir}/${name}`)
}

export function parentPath(path: string): string {
  const i = path.lastIndexOf('/')
  return i <= 0 ? '/' : path.slice(0, i)
}

export function baseName(path: string): string {
  return path.slice(path.lastIndexOf('/') + 1) || '/'
}

/** Breadcrumb parts of a path: "/" first, then each folder. */
export function crumbs(path: string): { name: string; path: string }[] {
  const out = [{ name: '/', path: '/' }]
  let at = ''
  for (const part of path.split('/').filter(Boolean)) {
    at += `/${part}`
    out.push({ name: part, path: at })
  }
  return out
}

/** True when `path` is `dir` or inside it. */
export function isInside(path: string, dir: string): boolean {
  return path === dir || path.startsWith(dir === '/' ? '/' : `${dir}/`)
}

/** A free name for a copy in the same folder: "a copy.txt", then "a copy 2.txt". Folders keep no extension. */
export function copyName(name: string, isDir: boolean, taken: ReadonlySet<string>): string {
  const dot = isDir ? -1 : name.lastIndexOf('.')
  const stem = dot > 0 ? name.slice(0, dot) : name
  const ext = dot > 0 ? name.slice(dot) : ''
  for (let n = 1; ; n++) {
    const next = `${stem} copy${n > 1 ? ` ${n}` : ''}${ext}`
    if (!taken.has(next)) return next
  }
}

/** A name a user typed is valid when it is not empty, not "." or "..", and has no slash or NUL. */
export function validName(name: string): boolean {
  return name !== '' && name !== '.' && name !== '..' && !/[/\0]/.test(name)
}
