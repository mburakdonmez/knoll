// Files and folders that the user picks or drops, with their paths relative
// to the drop folder.

export interface PickedFile {
  file: File
  /** Path relative to the target folder, for example "photos/2024/a.jpg". */
  rel: string
}

export interface Picked {
  files: PickedFile[]
  /** Folders without content: the upload makes them with mkdir. */
  emptyDirs: string[]
}

/** Files of an <input type="file">; a folder input sets webkitRelativePath. */
export function pickedFromInput(list: FileList | null): Picked {
  const files = Array.from(list ?? []).map((file) => ({ file, rel: file.webkitRelativePath || file.name }))
  return { files, emptyDirs: [] }
}

/** True when a drag carries files from outside the page. */
export function dragHasFiles(dt: DataTransfer | null): boolean {
  return !!dt && Array.from(dt.types ?? []).includes('Files')
}

/**
 * Files and folders of a drop. Folders are walked with webkitGetAsEntry.
 * The entries are read before the first await: the browser clears the
 * DataTransfer when the drop event ends.
 */
export async function pickedFromDrop(dt: DataTransfer): Promise<Picked> {
  const items = Array.from(dt.items ?? []).filter((i) => i.kind === 'file')
  const entries = items.map((i) => (typeof i.webkitGetAsEntry === 'function' ? i.webkitGetAsEntry() : null))
  if (items.length === 0 || entries.some((e) => !e)) {
    return { files: Array.from(dt.files ?? []).map((file) => ({ file, rel: file.name })), emptyDirs: [] }
  }
  const out: Picked = { files: [], emptyDirs: [] }
  for (const entry of entries) await walk(entry!, '', out)
  return out
}

async function walk(entry: FileSystemEntry, prefix: string, out: Picked): Promise<void> {
  const rel = prefix ? `${prefix}/${entry.name}` : entry.name
  if (entry.isFile) {
    const file = await new Promise<File>((resolve, reject) => (entry as FileSystemFileEntry).file(resolve, reject))
    out.files.push({ file, rel })
    return
  }
  if (!entry.isDirectory) return
  const children = await readAll((entry as FileSystemDirectoryEntry).createReader())
  if (children.length === 0) out.emptyDirs.push(rel)
  for (const child of children) await walk(child, rel, out)
}

/** readEntries answers in batches; an empty batch is the end. */
async function readAll(reader: FileSystemDirectoryReader): Promise<FileSystemEntry[]> {
  const all: FileSystemEntry[] = []
  for (;;) {
    const batch = await new Promise<FileSystemEntry[]>((resolve, reject) => reader.readEntries(resolve, reject))
    if (batch.length === 0) return all
    all.push(...batch)
  }
}
