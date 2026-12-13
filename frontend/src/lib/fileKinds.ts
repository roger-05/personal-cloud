import type { IconName } from '@/components/Icon';

const EXT: Record<string, IconName> = {
  pdf: 'pdf',
  doc: 'doc', docx: 'doc', odt: 'doc', rtf: 'doc', txt: 'doc', md: 'doc',
  xls: 'sheet', xlsx: 'sheet', ods: 'sheet', csv: 'sheet', tsv: 'sheet',
  ppt: 'slides', pptx: 'slides', odp: 'slides',
  js: 'code', ts: 'code', tsx: 'code', jsx: 'code', go: 'code', py: 'code', rs: 'code', c: 'code', h: 'code', cpp: 'code',
  java: 'code', sh: 'code', sql: 'code', html: 'code', css: 'code', json: 'code', xml: 'code', yml: 'code', yaml: 'code', toml: 'code',
  zip: 'archive', tar: 'archive', gz: 'archive', tgz: 'archive', '7z': 'archive', rar: 'archive', bz2: 'archive', xz: 'archive',
};

export function iconFor(mime: string, name: string): IconName {
  if (mime.startsWith('image/')) return 'image';
  if (mime.startsWith('video/')) return 'film';
  if (mime.startsWith('audio/')) return 'music';
  const dot = name.lastIndexOf('.');
  const ext = dot > 0 ? name.slice(dot + 1).toLowerCase() : '';
  if (EXT[ext]) return EXT[ext];
  if (/zip|tar|gzip|compressed|7z|rar|bzip/.test(mime)) return 'archive';
  return 'file';
}

export const CATEGORY_LABELS: Record<string, string> = {
  image: 'Images',
  video: 'Videos',
  audio: 'Audio',
  pdf: 'PDFs',
  document: 'Documents',
  spreadsheet: 'Spreadsheets',
  presentation: 'Presentations',
  archive: 'Archives',
  text: 'Text & code',
  other: 'Other',
  folder: 'Folders',
};

export function categoryIcon(category: string): IconName {
  switch (category) {
    case 'image': return 'image';
    case 'video': return 'film';
    case 'audio': return 'music';
    case 'pdf': return 'pdf';
    case 'document': return 'doc';
    case 'spreadsheet': return 'sheet';
    case 'presentation': return 'slides';
    case 'archive': return 'archive';
    case 'text': return 'code';
    case 'folder': return 'folder';
    default: return 'file';
  }
}
