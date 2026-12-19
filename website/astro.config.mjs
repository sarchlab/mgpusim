import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

function section(label, dir, pages, collapsed = true) {
  return {
    label, collapsed,
    items: pages.map(([page, label]) => ({ slug: dir + '/' + page, label })),
  };
}

const base = '/mgpusim';

export default defineConfig({
  site: 'https://sarchlab.github.io',
  base,
  trailingSlash: 'always',
  redirects: {
    '/validation/amd/': base + '/getting-started/accuracy/#amd-mi300x',
    '/validation/nvidia/': base + '/getting-started/accuracy/#nvidia-h100-pcie',
    '/validation/methodology/': base + '/getting-started/accuracy/',
    '/validation/limitations/': base + '/getting-started/accuracy/#check-your-workload',
    '/architecture/': base + '/#architecture',
    '/getting-started/introduction/': base + '/getting-started/installation/',
    ...Object.fromEntries(['overview', 'suites', 'microbenchmarks', 'libraries', 'languages', 'inference']
      .map(page => [`/workloads/${page}/`, base + '/getting-started/workloads/'])),
  },
  integrations: [starlight({
    title: 'MGPUSim',
    disable404Route: true,
    favicon: '/mgpusim.png',
    social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/sarchlab/mgpusim' }],
    customCss: ['./src/styles/docs.css'],
    sidebar: [
      section('Getting started', 'getting-started', [
        ['installation', 'Install and run'],
        ['choosing', 'Choose a GPU'], ['workloads', 'What can I run?'],
        ['amd', 'Run an AMD kernel'],
        ['nvidia', 'Replay an NVIDIA trace'],
        ['results', 'How to interpret results'],
        ['accuracy', 'How accurate is MGPUSim?'],
      ], false),
      section('AMD architecture', 'amd', [
        ['overview', 'System overview'], ['runtime', 'Runtime'], ['driver', 'Driver'],
        ['instinct', 'Inside an Instinct GPU'], ['command-processor', 'Command processor'],
        ['compute-unit', 'Compute unit'], ['memory-hierarchy', 'Memory hierarchy'],
        ['address-translation', 'Address translation'], ['multi-gpu', 'Multi-GPU systems'],
        ['device-configuration', 'Device configuration'],
      ]),
      section('NVIDIA architecture', 'nvidia', [
        ['overview', 'System overview'], ['collection', 'Collect a trace'], ['traces', 'Trace format and replay'],
        ['driver', 'Driver'], ['gpu', 'Inside an NVIDIA GPU'],
        ['dispatch', 'Thread block dispatch'], ['sm', 'Streaming multiprocessor'],
        ['smsp', 'SM sub-partition'], ['memory', 'Memory hierarchy'], ['configuration', 'Device configuration'],
      ]),
      section('Running experiments', 'experiments', [
        ['workgroup-scheduling', 'First architecture experiment'], ['design', 'Design an experiment'],
        ['results', 'Understand results'], ['monitoring', 'Monitor with AkitaRTM'], ['daisen', 'Trace analysis with Daisen'],
      ]),
      {slug: 'publications', label: 'Publications'},
    ],
  })],
});
