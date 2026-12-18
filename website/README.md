# MGPUSim website

The Astro landing page is in `src/pages/index.astro`. Starlight loads Markdown
from [docs/site](../docs/site). Add new slugs to the sidebar in
`astro.config.mjs`. Keep paths relative to the project base `/mgpusim/`.
Shared guides cover installation, workloads, experiments and validation. Put
device-specific implementation details in `amd/` or `nvidia/`. The architecture
map links matching research questions across the two guides. When moving a
guide, update internal links and preserve bookmarks in `src/pages/[legacy].astro`.

The transparent MGPUSim logo comes from the lab website's
[`static/mgpusim_logo.png`](https://github.com/sarchlab/sarchlab.github.io/blob/main/static/mgpusim_logo.png).

## Local preview

Use Node 24 and npm from this directory.

```sh
npm ci
npm run build
npm test
npm run preview
```

Open `/mgpusim/` at the printed host. For live editing use `npm run dev`.
Search indexes are generated in the production build.

## Releases and calibration

The site tracks main. Pull requests build and check the site. A push to main
touching the site or its workflow deploys it to GitHub Pages. The manual
workflow can publish main too. No database access or API key is required.

Update the calibration link, sample size, date and metrics together using
[the program-level stats response](https://sarchlab-calibration-report.netlify.app/api/v1/runs/mgpusim-mi300x-v5.7.2/stats?level=program).
Check the device, Full group, completion state and summary timestamp.
Keep the MI300X snapshot in sync with [AMD validation](../docs/site/validation/amd.md).
Keep MI355X reference counts in the AMD validation guide. The H100 study uses equal
weight per benchmark. Do not combine these into one accuracy statistic.

The former dashboard and its run paths link to the current report project.
The old dashboard's run IDs cannot be assumed to match report keys.
