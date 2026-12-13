// pdf.js needs its CMap (CJK encodings) and standard-font files to draw PDFs that do not embed their fonts.
// They are copied from node_modules into public/pdfjs before every build and dev start, and are not committed.
import { cpSync, mkdirSync, rmSync } from 'node:fs';

const from = new URL('../node_modules/pdfjs-dist/', import.meta.url);
const to = new URL('../public/pdfjs/', import.meta.url);
rmSync(to, { recursive: true, force: true });
mkdirSync(to, { recursive: true });
for (const dir of ['cmaps', 'standard_fonts']) cpSync(new URL(dir, from), new URL(dir, to), { recursive: true });
