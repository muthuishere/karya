import { defineCollection, z } from 'astro:content';
import { glob } from 'astro/loaders';

// docs/ is filled by scripts/sync-docs.mjs from the repo's own docs (never edited here).
const docs = defineCollection({
  loader: glob({ pattern: '*.md', base: './src/content/docs' }),
  schema: z.object({ title: z.string(), summary: z.string(), order: z.number(), source: z.string() }),
});

const blog = defineCollection({
  loader: glob({ pattern: '*.md', base: './src/content/blog' }),
  schema: z.object({ title: z.string(), summary: z.string(), date: z.coerce.date() }),
});

export const collections = { docs, blog };
