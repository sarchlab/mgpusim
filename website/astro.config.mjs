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
      { label: 'Getting Started', items: [
        'installation', 'getting-started', 'results',
        { slug: 'workgroup-scheduling', label: 'Your first architecture experiment' },
      ] },
      { label: 'Workloads and devices', items: ['workloads', 'devices'] },
      { label: 'Research', items: ['architecture', 'instinct', 'experiments', 'observability', 'validation', 'publications'] },
    ],
  })],
});
