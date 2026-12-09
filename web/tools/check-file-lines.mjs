import { readdir, readFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const MAX_LINES = 600;
const SRC_ROOT = fileURLToPath(new URL('../src', import.meta.url));
const CHECKED_EXTS = new Set(['.ts', '.svelte']);

async function collectFiles(dir) {
  const entries = await readdir(dir, { withFileTypes: true });
  const out = [];

  for (const entry of entries) {
    const fullPath = path.join(dir, entry.name);

    if (entry.isDirectory()) {
      out.push(...(await collectFiles(fullPath)));
    } else if (
      entry.isFile() &&
      CHECKED_EXTS.has(path.extname(entry.name)) &&
      !entry.name.endsWith('.test.ts')
    ) {
      out.push(fullPath);
    }
  }

  return out;
}

const files = await collectFiles(SRC_ROOT);
const violations = [];

for (const filePath of files) {
  const content = await readFile(filePath, 'utf8');
  const lineCount = content.length === 0 ? 0 : content.split('\n').length - (content.endsWith('\n') ? 1 : 0);

  if (lineCount > MAX_LINES) {
    violations.push({
      lineCount,
      relPath: path.relative(path.dirname(SRC_ROOT), filePath),
    });
  }
}

if (violations.length > 0) {
  violations.sort((a, b) => b.lineCount - a.lineCount);

  for (const v of violations) {
    process.stderr.write(`${v.lineCount} > ${MAX_LINES}: ${v.relPath}\n`);
  }

  process.exit(1);
}
