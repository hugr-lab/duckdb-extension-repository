# Wire fixtures, major 1

What kista 0.2 writes on each wire format another kista reads (spec 0046), as its own producers
wrote it once, between a source kista (`https://kista.example`, tenant `acme`, channel `prod`), a
gateway that mirrors it, and a site that had imported one bundle already and plans its next. The
gateway also subscribed to the source's feed when the files were written; spec 0053 (phase 3)
removed the feed, its statements and attestation keys, and their fixtures with them
(`attestation-keys.json`, `feed-request.json`, `feed-answer.json`, `feed-document.json`):

| File | Written by |
| --- | --- |
| `well-known.json` | the source's `GET <prefix>/.well-known/duckdb-extension-repo.json` |
| `names.json`, `revocations.json` | the source's `GET <prefix>/-/names` and `-/revocations` (spec 0053 phase 5b-1: still served, never read) |
| `plan.json` | the site's plan, encoded as `kista admin bundle plan` writes it: a cell it holds (its etag and body hash, its entry's versions), a feed body with the last statement received (a member no release since spec 0053 reads), `accepts_revocations` (a member kista no longer has since spec 0053 phase 5b-1: its reader ignores it until phase 6c makes the fixtures again), and `tenant`, the site's tenant (a member kista no longer writes since spec 0053 phase 5b-6: a plan names no tenant; its reader takes it as information only) |
| `bundle.kbundle` | the gateway's export for that plan, signed: a file, the source's `.well-known` file, a licence, a revocation (a member kista no longer has since spec 0053 phase 5b-1: its reader ignores it; the wire test reads it apart), and the statements with their document (entries an import since spec 0053 reads through) |
| `index.info.json`, `part.info.json`, `build.info.json`, `icon.png` | the source's index (spec 0050): `GET <prefix>/-/index.info.json` (the signed root, public view), `-/index/wire.info.json` (the part: metadata, an icon, the build served, the build yanked), the info beside the build served (it names the build and lists nothing: documents are not served yet), and the icon at the path the part gives |
| `partial.info.json`, `suspended-part.info.json` | the same source suspended, as a token holding `install` on one name reads it: a root with `partial: true`, and that name's part, which only takes away: one `revoked` row, a publisher's withdrawal (a take-back since spec 0053 phase 5b-1) with its `reason` |
| `index-well-known.json` | the `.well-known` file of the source that wrote the index's files: they were added by a later run than the files above, whose keys were thrown away, so the root is signed by this file's key |
| `SHA256SUMS` | the SHA-256 of each file above, as written (a line is written once, with its file, and goes with it) |

Not from a kista producer: the licence inside the bundle is signed as an issuer signs one, with
the repository's test licence key (kista issues no licence; the bundle carries the token as the
gateway stored it). There is no fixture of `-/licenses`. Only public material is here: public keys,
signed statements, a signed manifest; the keys that signed them were made for the occasion and
thrown away.

They are never edited or regenerated. `internal/api/wire_test.go` (`TestWireFixtures`), at every
run:

- checks each file against `SHA256SUMS`, so a hand edit fails;
- makes the same things again with the release's producers and fails if one no longer writes a
  member a fixture has, but for the members spec 0053 removed: with the feed (a plan's and a
  manifest's `feeds`), in phase 5b-1 with the remote's revocations (a plan's
  `accepts_revocations`, a manifest's sources' `revocations`), and in phase 5b-6 with the plan's
  tenant (a plan's `tenant`, a manifest's `plan.tenant`);
- reads them with the release's readers: a mirror's run over `well-known.json` and `names.json`,
  which never reads `-/revocations` (spec 0053 phase 5b-1); an import of `bundle.kbundle` with its
  licence, its revocation ignored (the wire test reads it apart, as a removed member), its statements read through; the index's readers (`internal/info`) over the root (verified with
  `index-well-known.json`'s key), the part and the info by their hashes, and the icon by its hash;
  the partial root (not complete: it removes no name) and the suspended part by its hash;
- gives `plan.json` to an exporter, which takes its request. The plan pins the keys of the source
  the fixtures were made with, so a later run's source does not match them and the export carries
  nothing of it: only the plan's reading is checked there, not a bundle made from it.

A format's next major gets its own directory.
