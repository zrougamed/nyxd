# nyxd.io

The source of <https://nyxd.io>, built with [Docusaurus](https://docusaurus.io/). It needs Node.js 20 or later
and [Bun](https://bun.sh).

```bash
bun install
bun run start        # local server with live reload
bun run typecheck
bun run build        # output in build/; fails on broken links
```

The API pages in `docs/reference/api` are generated. After changing `docs/openapi.yaml` in the repository root:

```bash
cp ../docs/openapi.yaml static/openapi.yaml
bun run docusaurus clean-api-docs nyxd -p openapi
bun run docusaurus gen-api-docs nyxd -p openapi
```

The **Website** workflow builds every pull request and publishes `main` to GitHub Pages.
