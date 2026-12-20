import { defineConfig } from 'astro/config';
import react from '@astrojs/react';

// Published at https://muthuishere.github.io/karya/ (GitHub Pages project site).
export default defineConfig({
  site: 'https://muthuishere.github.io',
  base: '/karya',
  trailingSlash: 'ignore',
  integrations: [react()],
  markdown: {
    shikiConfig: {
      themes: { light: 'github-light', dark: 'github-dark' },
      defaultColor: false,
      wrap: false,
    },
  },
});
