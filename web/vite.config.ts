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

export default defineConfig({
  base: '/',
  plugins: [
    tailwindcss(),
    svelte(),
    svelteTesting(),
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
