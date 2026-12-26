import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import { vitePreprocess } from '@sveltejs/vite-plugin-svelte';
import { defineConfig } from 'vitest/config';

function isBasePath(path: string): path is '' | `/${string}` {
  return path === '' || path.startsWith('/');
}

const base = process.env.HULA_UI_BASE ?? '/analytics';
if (!isBasePath(base)) {
  throw new Error('HULA_UI_BASE must be empty or start with a slash');
}

export default defineConfig({
  plugins: [
    sveltekit({
      preprocess: vitePreprocess(),
      alias: { '$lib': 'src/lib' },
      adapter: adapter({
        pages: 'build',
        assets: 'build',
        fallback: 'index.html',
        precompress: false,
        strict: true,
      }),
      paths: {
        base,
      },
    }),
  ],
  test: {
    include: ['src/**/*.{test,spec}.{js,ts}'],
    environment: 'node',
  },
  // Set NODE_EXTRA_CA_CERTS when the local backend uses a private issuer.
  server: {
    proxy: {
      '/api': {
        target: process.env.HULA_API_URL ?? 'https://localhost:8443',
        changeOrigin: true,
        secure: true,
      },
    },
  },
});
