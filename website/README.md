# MGPUSim website

The Astro landing page is in `src/pages/index.astro`. Starlight loads Markdown
from [docs/site](../docs/site). Add new slugs to the sidebar in
`astro.config.mjs`. Keep paths relative to the project base `/mgpusim/`.
Getting Started covers GPU selection, workloads, results and accuracy. Put
device-specific implementation details in `amd/` or `nvidia/`. When moving a
guide, update internal links and preserve bookmarks with redirects.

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
Keep the MI300X snapshot in sync across the [README badges](../README.md#accuracy-and-validation),
[homepage](src/pages/index.astro) and [accuracy guide](../docs/site/getting-started/accuracy.md).
The H100 study uses equal weight per benchmark. Keep the results separate.

The former dashboard and its run paths link to the current report project.
The old dashboard's run IDs cannot be assumed to match report keys.
