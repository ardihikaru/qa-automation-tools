import { execSync } from 'node:child_process';
import { defineConfig, loadEnv } from 'vite';
import react from '@vitejs/plugin-react';

/** Short HEAD SHA of the local checkout, for dev builds that get no VITE_GIT_SHA. */
function localGitSha(): string {
  try {
    const sha = execSync('git rev-parse --short=7 HEAD', { stdio: ['ignore', 'pipe', 'ignore'] }).toString().trim();
    const dirty = execSync('git status --porcelain --untracked-files=no -- .', { stdio: ['ignore', 'pipe', 'ignore'] })
      .toString()
      .trim();
    return dirty ? `${sha}-dirty` : sha;
  } catch {
    return '';
  }
}

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, process.cwd(), '');
  
  const apiUrl = env.VITE_API_URL || 'http://localhost:8080';

  // Build identity shown in the sidebar. The Docker build passes VITE_GIT_SHA/VITE_BUILD_TIME
  // (from deploy.sh); a local dev server falls back to the checkout's HEAD.
  const gitSha = env.VITE_GIT_SHA || localGitSha() || 'unknown';
  const buildTime = env.VITE_BUILD_TIME || '';

  return {
    plugins: [react()],
    define: {
      __APP_COMMIT__: JSON.stringify(gitSha),
      __APP_BUILD_TIME__: JSON.stringify(buildTime),
    },
    server: {
      port: parseInt(env.VITE_DEV_SERVER_PORT || '3000', 10),
      host: true,
      // Reverse-proxied hostnames must be allow-listed in Vite 5.
      // Set VITE_ALLOWED_HOSTS=a,b,c in .env to extend at runtime.
      allowedHosts: [
        'localhost',
        '127.0.0.1',
        'qa-tool.local.mfardiansyah.id',
        ...(env.VITE_ALLOWED_HOSTS || '')
          .split(',')
          .map((h) => h.trim())
          .filter(Boolean),
      ],
      proxy: {
        '/api': {
          target: apiUrl,
          changeOrigin: true,
        },
        // The restart dialog polls /health (production nginx proxies it too).
        '/health': {
          target: apiUrl,
          changeOrigin: true,
        },
      },
    },
    build: {
      outDir: 'dist',
      sourcemap: env.VITE_APP_DEBUG === 'true',
    },
  };
});