# scripts/

Python that uses only the standard library, so there is nothing to install. Three checks need more
than `python3`: `check_reachability.py` needs a Go toolchain, `check_adversary_shape.py` needs git,
and `check_scheduled_workflow_proof.py` needs git and the GitHub API (`--offline` skips the API).

These are **repo lints**. Each one exists because a green check can be a green check
for the wrong reason — a gate that reads source text and promises runtime behaviour, a
test that skips in every job that runs it, a cited test that does not exist, a
mechanism the linker dropped out of the shipped binary. Each lint makes one of those
loud.

## The shared walk

Checks that walk the tree do it through `repo_walk.repo_files`, which prunes
any directory below the root holding a `.git` entry. That is what makes a directory a
DIFFERENT checkout — a `.git` file for a `git worktree`, a `.git` directory for a
nested clone — so a lint run on a machine with other checkouts under the root judges
this tree only. `check_adversary_shape.py` lists files with `git ls-files` instead, which has
the same effect. Use one of the two for any new check; `rglob` from the root reads other
checkouts too.

## The checks

| Script | Fails the build when |
| --- | --- |
| `check_adversary_shape.py` | a comment newly claims that an adversary *cannot* do something, and no fixture grants the adversary the capability the defence assumes it lacks |
| `check_cited_tests.py` | a Go comment, string or doc cites a `TestXxx` with no `func TestXxx(` anywhere; **or** a `path.go:NNN` coordinate no longer points at the symbol cited beside it |
| `check_conflict_markers.py` | an unresolved git merge-conflict marker reaches a branch |
| `check_reachability.py` | a symbol in `reachability_lanes.txt` is missing from the linked `./cmd/silt` binary and `reachability_postures.md` does not say its lane **cannot be exercised**, or says so about a symbol that is there |
| `check_scheduled_workflow_proof.py` | a changed `on: schedule:` workflow has no `workflow_dispatch` run that concluded success, verified against the GitHub API |
| `check_short_dark_tests.py` | a test self-skips under `-short` and every merge-gating `go test` that covers it passes `-short` — a green check containing zero execution |
| `check_source_gates.py` | a test that reads the project's own `.go` source does not say so in its failure text, or neither names its runtime cover nor marks itself `UNGATED:` |
| `check_tenet_qualifiers.py` | `docs/TENETS.md`'s Sybil-composition claim drops its design-target qualifier and reads as an achieved property |
| `repo_walk.py --self-test` | the shared file walk descends into a nested checkout, or excludes a directory of this tree that merely looks like one |

All of these run in CI. Each exits `0` on pass and non-zero on failure, and prints what it found.

`check_adversary_shape.py` runs as a ratchet. A fixed list of older claims is let through, and a new
one fails. Growing that list takes an edit to `RATCHET` and `RATCHET_COUNT` together.

```sh
(
  status=0
  for c in adversary_shape cited_tests conflict_markers reachability \
           scheduled_workflow_proof short_dark_tests source_gates tenet_qualifiers; do
    python3 "scripts/check_$c.py" || { echo "FAILED: $c"; status=1; }
  done
  python3 scripts/repo_walk.py --self-test || { echo "FAILED: repo_walk"; status=1; }
  exit "$status"
)
```

## Data files

| File | Read by |
| --- | --- |
| `cited_tests_allowlist.txt` | `check_cited_tests.py` — deliberately historical citations, each with a reason |
| `short_dark_tests_allowlist.txt` | `check_short_dark_tests.py` — dark tests permitted, each with a written reason |
| `reachability_lanes.txt` | `check_reachability.py` — lane → client entry symbol |
| `reachability_postures.md` | `check_reachability.py` — what each lane's posture is |
| `../.github/scheduled-workflow-proofs.tsv` | `check_scheduled_workflow_proof.py` — the run that proves each changed scheduled workflow |

In `short_dark_tests_allowlist.txt`, a `Test…` name inside a reason must resolve to a real test
that is not itself dark, and a row for a test that is no longer dark fails as stale.
