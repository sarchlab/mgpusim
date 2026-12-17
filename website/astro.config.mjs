import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

export default defineConfig({
  site: 'https://sarchlab.github.io',
  base: '/mgpusim',
  trailingSlash: 'always',
  integrations: [starlight({
    title: 'MGPUSim',
    disable404Route: true,
    favicon: '/mgpusim.png',
    social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/sarchlab/mgpusim' }],
    customCss: ['./src/styles/docs.css'],
    sidebar: [
      { label: 'Start here', items: ['getting-started', 'workloads', 'devices'] },
      { label: 'Research', items: ['architecture', 'instinct', 'experiments', 'workgroup-scheduling', 'observability', 'validation', 'publications'] },
    ],
  })],
});
