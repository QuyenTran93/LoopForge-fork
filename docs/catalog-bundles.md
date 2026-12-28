# Catalog bundles: export and import

A catalog bundle is one `<name>.loopforge-bundle.json` file that carries roles,
LOOPs, rules, skills, MCP servers and sandboxes from one project to another, or from one
LoopForge installation to another. Export it from the asset pages. Import it
with the import wizard on the same pages.

Design and API background: [plan](plans/2026-12-20-catalog-bundle-import-export.md),
`docs/api/openapi.yaml` (`bundles_export`, `bundles_import_preview`, `bundles_import`).

## What a bundle contains

| Field | Meaning |
| --- | --- |
| `formatVersion` | Always `1`. Other versions are refused (`bundle_format_unsupported`). |
| `kind` | Always `loopforge.bundle`. |
| `exportedAt`, `source` | When and where it was exported. Informational only. |
| `manifest.assets[]` | One entry per asset: `type` (`workflow` = LOOP, `agent` = role, `rule`, `skill`, `mcp`, `sandbox`), `id`, `name`, `sha256`, `root` (selected by the user), `dependsOn[]` (`external: true` = not in the bundle). |
| `manifest.files[]` | Binary files of skills and uploaded MCP programs: path, size, `sha256`, mode. |
| `manifest.secrets[]` | Credentials removed from MCP headers and environment variables, and every non-empty sandbox environment value that is not a `${secret:NAME}` reference: `ref`, asset, field, name. |
| `manifest.requirements[]` | Things the assets need that are never exported (sandbox, executor, project credentials, approvers, knowledge base, notifications). |
| `assets` | The definitions, by type. `assets.sandboxes` is only present when the bundle has sandboxes, so bundles from older versions keep their checksum. |
| `files` | File contents, base64. |
| `checksum` | sha256 over the canonical JSON of `formatVersion`, `kind`, `manifest`, `assets` and `files`. |

Re-formatting the JSON (indentation, key order) keeps the bundle valid. Editing
the content does not: the checksum, or the sha256 of the changed asset or file,
no longer matches and the import is refused. Export the bundle again instead
of editing it by hand.

The whole bundle is limited to 64 MiB, and one export to 200 selected assets.

## Security

- **Secrets are never exported.** A literal value in an MCP header or
  environment variable is replaced by `${bundle-secret:<ref>}` and listed in
  `manifest.secrets`. References to platform secrets (`${secret:NAME}`) stay
  as they are.
- **Sandbox environment values are never exported**, secret or not (`PATH`
  too): each becomes `${bundle-secret:sandbox.<sandboxId>.environment.<NAME>}`
  (the `sandbox.` prefix keeps it apart from an MCP server with the same ID).
  Empty values and `${secret:NAME}` references stay. Enter the values again on
  import.
- **Literal secrets in free text block the export.** If a prompt, rule,
  skill file or script contains something that looks like a token or key, the
  export fails and the dialog lists where (asset, field, line). Replace it
  with a `${secret:NAME}` reference or remove it, then export again. The
  server never shows the secret itself.
- **Owners, members and runtime data are removed**: owner and project IDs,
  sharing, execution machines, project credential IDs, approver users,
  notifications, knowledge references, run state, revisions and timestamps.
- **Permissions**: exporting needs read access to every exported asset;
  uploaded MCP program files need edit access to that MCP. Importing needs
  write access to the destination project, and overwriting needs write access
  to the existing asset.
- Secrets typed into the import wizard are sent only with the final import
  request. They are not kept in the browser and are cleared when the wizard
  closes.

## Sandboxes

A sandbox profile travels in a bundle in two ways:

- **Selected directly** from the Sandboxes page (Export in the page header or
  in the sandbox detail).
- **With a LOOP**: tick *Include sandbox* in the export dialog (off by
  default; shown when a selected LOOP, or a LOOP nested in it, has a fixed
  sandbox). The sandbox of every exported LOOP is added, nested LOOPs too
  when *Include dependencies* is on. A LOOP's sandbox is
  added when the LOOP's project and you can see it. Otherwise the LOOP keeps a
  `sandbox` requirement.

A Docker sandbox carries its Dockerfile and build-context files (inline text,
at most 1 MiB per file and 8 MiB per sandbox, scanned for literal secrets like
other text; in a Dockerfile also Docker's legacy `ENV NAME value` form,
read across `\` continuation lines, when NAME ends with a credential word such
as `API_TOKEN` or `SECRET_KEY`; `$NAME` references and an empty `ENV`/`ARG`
`NAME=` followed by other variables are fine). A native sandbox carries no Dockerfile; its environment travels
as placeholders (see Security). Privileged mode and CPU / memory / storage
limits are listed as `sandbox` requirements: the destination runner must
support them. The platform default sandbox (`generic-docker`) exists on every
installation and is never exported.

On import the sandbox is written into the destination project (create,
rename, skip or overwrite like other assets; an overwrite replaces the sandbox
and keeps no revision). It is written in the same transaction as the LOOPs,
before them: if a LOOP fails, the sandbox is not written either.

## Export

| Page | Where |
| --- | --- |
| Roles | Row menu `⋯` → Export, or Export in the role dialog |
| LOOP | Card menu `⋯` → Export, or Export in the designer toolbar (saved version) |
| Rules / Skills | Export in the page header (every asset in the current filter), or in the detail header |
| MCP | Export on an added MCP card |
| Sandboxes | Export in the page header (every sandbox in the current filter), or in the sandbox detail; the default sandbox `generic-docker` has none |

The dialog has **Include dependencies** (on by default): nested LOOPs, the
roles of LOOP steps, and the rules, skills and MCP servers those roles use.
Sandboxes are not dependencies: a LOOP's sandbox is added only with
**Include sandbox** (see Sandboxes). Turn it off to export only the selected assets; references to other assets are
then listed as external and must exist in the destination.

## Import

Open **Import bundle** in the header of the Roles, LOOP, Rules, Skills, MCP or
Sandboxes page. The button is shown when you can write to the current project. Every
page opens the same wizard:

1. **Choose file** — pick or drop the `.loopforge-bundle.json` file. It is
   read in the browser and sent as is; nothing is written yet.
2. **Destination**
   - *Destination project*: only projects you can write to; the current
     project is selected.
   - *Share*: imported roles, LOOPs, rules, skills and sandboxes (with their
     environment values) become visible to other projects (normal sharing
     rules apply).
   - *MCP scope* (only when the bundle has MCP servers): this project, or
     personal (only you).
   - *LOOP sandbox* (only when the bundle has LOOPs): let the Agent choose, or
     a sandbox of the destination project. When the bundle carries the LOOP's
     sandbox, *Use the sandbox in the bundle* is selected: the sandbox is
     imported into the destination project and the LOOP uses it. When some
     LOOPs of the bundle have no bundled sandbox, *Sandbox for the other
     LOOPs* (let the Agent choose, or a destination sandbox) applies to those
     only (`target.keepBundledSandbox`). Choosing another sandbox in *LOOP
     sandbox* makes every LOOP use that one (the bundled sandbox is still
     imported). A chosen sandbox that is not available in the destination
     blocks every LOOP, also those whose sandbox is in the bundle.
3. **Preview** — the server checks every asset against the destination and
   answers with a status:

   | Status | Meaning | What you can do |
   | --- | --- | --- |
   | New | No asset with this ID in the destination. | — |
   | ID exists | An asset with this ID already exists. | Choose **Skip** (use the existing one; references point to it), **Import with new ID** (suggested `<id>-copy`; every reference in the bundle follows), or **Overwrite existing** (the old content is kept as a revision; a sandbox keeps no revision and its environment values not entered again are lost). |
   | Reserved ID | The ID belongs to a built-in template. | Skip or import with a new ID; overwrite is not offered. |
   | Missing dependency | A referenced asset, executor or sandbox is neither in the bundle nor in the destination. | Read the reason; fix the destination or export again with dependencies. |
   | No permission | You cannot write or overwrite this asset. | Choose another project or another decision. |
   | Invalid | The decision or the asset cannot be imported (bad new ID, two assets with one ID, a LOOP cycle). | Read the reason and change the decision. |

   Every change of destination or decision asks for a new preview. You can go
   on only when nothing is undecided, missing, forbidden or invalid.
4. **Secrets** (only when the bundle lists secrets) — one password field per
   MCP header or environment value and per sandbox environment value. Leave a
   field empty to configure it later: the MCP or sandbox is imported without
   that key (a sandbox environment variable left empty is dropped, not set to
   an empty string) and the result lists it.
5. **Confirm** — check the summary (new, overwrite, new ID, skip) and select
   **Import**. The import is written in one transaction: if any asset fails,
   nothing is written.

After the import a message shows how many assets were created, overwritten
and skipped, and the lists refresh. If something still has to be configured
(MCP credentials, sandbox environment values, project credentials,
approvers…), the wizard lists it with a link to the MCP page, the sandbox
detail on the Sandboxes page or the credentials page.

### Import errors

| Message | Cause | Next step |
| --- | --- | --- |
| Not a LoopForge bundle, or format version not supported | `formatVersion` ≠ 1 or not a bundle | Export again with the current LoopForge version. |
| Checksum does not match | The file was edited or damaged after export | Export the original bundle again. |
| Exceeds the 64 MiB limit | The file or request is larger than 64 MiB | Export fewer assets. |
| Over an import limit | A field or count bound (names the bound) | Reduce the asset as named. |
| No write access to the destination | Not a writer of the destination project | Choose another project. |
| Server busy | Other imports are running | Try again in a moment. |

## Automation

The same operations are available through the REST API and the MCP tools
`bundles_export`, `bundles_import_preview` and `bundles_import`. Both import
calls take the same body:

```json
{
  "bundle": { "...": "the bundle file content" },
  "target": { "projectId": "p1", "shared": false, "mcpScope": "project", "autoSelectSandbox": true },
  "decisions": { "agent/dev": { "action": "rename", "newId": "dev-copy" } },
  "secrets": { "gh.headers.Authorization": "Bearer …" }
}
```

`decisions` are keyed `<type>/<bundle id>`; `secrets` by `manifest.secrets[].ref`.
The preview never writes. The commit computes the preview again and answers
409 `bundle_import_blocked` with the plan when something is still unresolved.
