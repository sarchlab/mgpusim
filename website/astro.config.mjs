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
  redirects: { '/getting-started/introduction/': base + '/getting-started/installation/' },
  integrations: [starlight({
    title: 'MGPUSim',
    disable404Route: true,
    favicon: '/mgpusim.png',
    social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/sarchlab/mgpusim' }],
    customCss: ['./src/styles/docs.css'],
    sidebar: [
      section('Getting started', 'getting-started', [
        ['installation', 'Install and run'],
        ['choosing', 'Choose a model'], ['amd', 'Run an AMD kernel'],
        ['nvidia', 'Replay an NVIDIA trace'],
        ['results', 'How to interpret results'],
      ], false),
      section('Workloads', 'workloads', [
        ['overview', 'Overview'], ['microbenchmarks', 'Microbenchmarks'],
        ['suites', 'Application suites'], ['libraries', 'GPU libraries'],
        ['languages', 'GPU languages'], ['inference', 'LLM inference'],
      ]),
      'architecture',
      section('AMD architecture', 'amd', [
        ['overview', 'System overview'], ['runtime', 'Runtime'], ['driver', 'Driver'],
        ['instinct', 'Inside an Instinct GPU'], ['command-processor', 'Command processor'],
        ['compute-unit', 'Compute unit'], ['memory-hierarchy', 'Memory hierarchy'],
        ['address-translation', 'Address translation'], ['multi-gpu', 'Multi-GPU systems'],
        ['device-configuration', 'Device configuration'],
      ]),
      section('NVIDIA architecture', 'nvidia', [
        ['overview', 'System overview'], ['collection', 'Collect a trace'], ['traces', 'Trace format and replay'],
        ['driver', 'Driver'], ['dispatch', 'Thread block dispatch'], ['sm', 'Streaming multiprocessor'],
        ['smsp', 'SM sub-partition'], ['memory', 'Memory hierarchy'], ['configuration', 'Device configuration'],
      ]),
      section('Running experiments', 'experiments', [
        ['workgroup-scheduling', 'First architecture experiment'], ['design', 'Design an experiment'],
        ['results', 'Understand results'], ['monitoring', 'Monitor with AkitaRTM'], ['daisen', 'Trace analysis with Daisen'],
      ]),
      section('Validation', 'validation', [
        ['methodology', 'Calibration methodology'], ['amd', 'AMD results'],
        ['nvidia', 'NVIDIA results'], ['limitations', 'Modeling limits'],
      ]),
      {slug: 'publications', label: 'Publications'},
    ],
  })],
});
