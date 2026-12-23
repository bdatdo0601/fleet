import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwindcss from '@tailwindcss/vite';
import { svelteTesting } from '@testing-library/svelte/vite';
import { VitePWA } from 'vite-plugin-pwa';
import { defineConfig } from 'vitest/config';

const distDir = path.resolve(__dirname, '../internal/server/web/dist');

function keepDistGitkeep() {
  return {
    name: 'keep-dist-gitkeep',
    closeBundle() {
      fs.mkdirSync(distDir, { recursive: true });
      fs.writeFileSync(path.join(distDir, '.gitkeep'), '');
    },
  };
}

// WARNING: @novnc/novnc@1.7 top-level await on VideoDecoder.flush() hangs Android hardware decoders; keep the probe backgrounded and bounded.
function fixNoVncWebCodecsProbe() {
  const topLevelAwait = 'supportsWebCodecsH264Decode = await _checkWebCodecsH264DecodeSupport();';
  const flushCall = 'await decoder.flush();';

  return {
    name: 'fix-novnc-webcodecs-probe',
    transform(code: string, id: string) {
      const normalized = id.replaceAll('\\', '/');

      if (!normalized.endsWith('/@novnc/novnc/core/util/browser.js')) {
        return null;
      }

      let next = code;

      if (next.includes(flushCall)) {
        next = next.replace(
          flushCall,
          [
            'let flushTimer;',
            'try {',
            '  await Promise.race([',
            '    decoder.flush(),',
            '    new Promise((_, reject) => { flushTimer = setTimeout(() => reject(new Error("WebCodecs probe timeout")), 1500); }),',
            '  ]);',
            '} finally {',
            '  clearTimeout(flushTimer);',
            '  try { decoder.close(); } catch {}',
            '}',
          ].join('\n')
        );
      }

      if (next.includes(topLevelAwait)) {
        next = next.replace(
          topLevelAwait,
          'void _checkWebCodecsH264DecodeSupport().then((ok) => { supportsWebCodecsH264Decode = ok; }, () => { supportsWebCodecsH264Decode = false; });'
        );
      }

      return next === code ? null : { code: next, map: null };
    },
  };
}

const isVitest = Boolean(process.env.VITEST);

export default defineConfig({
  base: '/',
  plugins: [
    fixNoVncWebCodecsProbe(),
    ...(isVitest ? [] : [tailwindcss()]),
    svelte(),
    svelteTesting(),
    ...(isVitest
      ? []
      : [
          VitePWA({
            strategies: 'injectManifest',
            srcDir: 'src',
            filename: 'sw.ts',
            injectRegister: null,
            manifest: false,
            injectManifest: {
              globPatterns: ['**/*.{js,css,html,svg,png,woff2,webmanifest}'],
            },
          }),
        ]),
    {
      name: 'fleet-build-id',
      apply: 'build',
      transformIndexHtml: {
        order: 'post',
        handler(html) {
          const content = createHash('sha256').update(html).digest('hex').slice(0, 20);

          return [{ tag: 'meta', attrs: { name: 'fleet-build', content }, injectTo: 'head' }];
        },
      },
    },
    keepDistGitkeep(),
  ],
  build: {
    target: 'es2022',
    outDir: distDir,
    assetsDir: 'assets',
    emptyOutDir: true,
    sourcemap: false,
    cssCodeSplit: false,
  },
  server: {
    proxy: {
      '/v1': 'http://127.0.0.1:8080',
      '/assistant-widget': 'http://127.0.0.1:8080',
    },
  },
  test: {
    environment: 'jsdom',
    execArgv: ['--no-experimental-webstorage'],
    globals: true,
    include: ['src/**/*.test.ts'],
  },
});
