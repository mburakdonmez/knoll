import type { ReactNode } from 'react'
import type { FileEntry } from '../../../api/fs'
import { isDirLike, previewKind } from './format'

// Same stroke style as components/Icons.tsx.
function Svg({ size = 16, children }: { size?: number; children: ReactNode }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {children}
    </svg>
  )
}

const P = (d: string) => <path d={d} />

export const BackIcon = () => <Svg>{P('M19 12H5M12 19l-7-7 7-7')}</Svg>
export const UpIcon = () => <Svg>{P('M12 19V5M5 12l7-7 7 7')}</Svg>
export const HomeIcon = () => <Svg>{P('M3 11 12 3l9 8M5 9.5V21h5v-6h4v6h5V9.5')}</Svg>
export const RefreshIcon = () => <Svg>{P('M21 12a9 9 0 1 1-2.6-6.4M21 3v6h-6')}</Svg>
export const EyeIcon = () => (
  <Svg>
    {P('M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z')}
    <circle cx="12" cy="12" r="3" />
  </Svg>
)
export const UploadIcon = () => <Svg>{P('M12 16V4M6 10l6-6 6 6M4 20h16')}</Svg>
export const UploadFolderIcon = () => <Svg>{P('M3 6h6l2 2h10v11H3zM12 17v-6M9 13.5l3-3 3 3')}</Svg>
export const DownloadIcon = () => <Svg>{P('M12 4v12M6 10l6 6 6-6M4 20h16')}</Svg>
export const NewFolderIcon = () => <Svg>{P('M3 6h6l2 2h10v11H3zM12 11v5M9.5 13.5h5')}</Svg>
export const NewFileIcon = () => <Svg>{P('M6 3h8l4 4v14H6zM14 3v4h4M12 11v6M9 14h6')}</Svg>
export const RenameIcon = () => <Svg>{P('M4 20h4L19 9l-4-4L4 16zM13.5 6.5l4 4')}</Svg>
export const CopyIcon = () => (
  <Svg>
    <rect x="9" y="9" width="11" height="11" rx="2" />
    {P('M5 15V5a2 2 0 0 1 2-2h8')}
  </Svg>
)
export const PasteIcon = () => (
  <Svg>
    <rect x="5" y="4" width="14" height="17" rx="2" />
    {P('M9 4V2.5h6V4M9 11h6M9 15h4')}
  </Svg>
)
export const TrashIcon = () => <Svg>{P('M4 7h16M10 11v6M14 11v6M6 7l1 13h10l1-13M9 7V4h6v3')}</Svg>
export const InfoIcon = () => (
  <Svg>
    <circle cx="12" cy="12" r="9" />
    {P('M12 11v6M12 7.5v.5')}
  </Svg>
)
export const OpenIcon = () => <Svg>{P('M14 4h6v6M20 4l-9 9M18 14v6H4V6h6')}</Svg>
export const EditIcon = () => <Svg>{P('M4 20h4L19 9l-4-4L4 16z')}</Svg>
export const LinkIcon = () => <Svg>{P('M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1')}</Svg>
export const SizeIcon = () => <Svg>{P('M4 20h16M7 20V12M12 20V6M17 20v-4')}</Svg>
export const RootIcon = () => <Svg>{P('M12 3 4 6v6c0 5 3.5 8 8 9 4.5-1 8-4 8-9V6z')}</Svg>

export function FolderIcon() {
  return <Svg>{P('M3 6h6l2 2h10v11H3z')}</Svg>
}
function FileIcon() {
  return <Svg>{P('M6 3h8l4 4v14H6zM14 3v4h4')}</Svg>
}
function TextFileIcon() {
  return <Svg>{P('M6 3h8l4 4v14H6zM14 3v4h4M9 12h6M9 16h6')}</Svg>
}
function ImageFileIcon() {
  return (
    <Svg>
      <rect x="3" y="4" width="18" height="16" rx="2" />
      <circle cx="9" cy="10" r="2" />
      {P('m21 16-5-5-9 9')}
    </Svg>
  )
}
function OtherIcon() {
  return (
    <Svg>
      <circle cx="12" cy="12" r="8" />
      {P('M8 12h8')}
    </Svg>
  )
}

/** Icon for a row: folder, text, image, other file, special file. Links get a small link mark. */
export function EntryIcon({ entry }: { entry: FileEntry }) {
  const target = entry.type === 'link' ? entry.link_type : entry.type
  let icon: ReactNode
  if (isDirLike(entry)) icon = <FolderIcon />
  else if (target === 'other' || (entry.type === 'link' && !target)) icon = <OtherIcon />
  else {
    const kind = previewKind(entry.name)
    icon = kind === 'image' ? <ImageFileIcon /> : kind === 'text' ? <TextFileIcon /> : <FileIcon />
  }
  return (
    <span className={`fb-icon fb-icon-${isDirLike(entry) ? 'dir' : 'file'}`} data-type={entry.type}>
      {icon}
      {entry.type === 'link' && (
        <span className="fb-link-mark">
          <LinkIcon />
        </span>
      )}
    </span>
  )
}
