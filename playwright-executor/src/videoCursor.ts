/**
 * The cursor overlay for evidence videos (evidence/video-cursor.cjs). case_run imports it from the
 * generated evidence config only when it is present, loads, and EXECUTOR_VIDEO_CURSOR is not 0: a
 * config Playwright cannot load would abort the whole run.
 */
import * as fs from 'fs';
import * as path from 'path';

/** dist/src/videoCursor.js -> <package>/evidence/video-cursor.cjs. */
export const VIDEO_CURSOR_PATH = path.resolve(__dirname, '..', '..', 'evidence', 'video-cursor.cjs');

export function resolveVideoCursor(env: Record<string, string | undefined>, file: string = VIDEO_CURSOR_PATH): string {
  if (env.EXECUTOR_VIDEO_CURSOR === '0') return '';
  try {
    if (!fs.statSync(file).isFile()) return '';
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const mod = require(file) as { install?: unknown };
    return typeof mod?.install === 'function' ? file : '';
  } catch {
    return '';
  }
}
