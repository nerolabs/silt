#!/usr/bin/env python3
"""Says whether a change is text only, so CI can skip the jobs that text cannot affect.

usage: ci_scope.py BASE HEAD     prints `code=true` or `code=false`, for $GITHUB_OUTPUT
       ci_scope.py --self-test

Text is website/, docs/, Markdown, and the two files that serve and check the site. Any other
path is code, and so is every case this script cannot decide: an unknown base, an empty change
or a git error. The tests that read the text still run on a text-only change (the `text` job).
"""
import subprocess
import sys

TEXT_FILES = {"netlify.toml", "scripts/check_docs_pages.py"}


def is_text(path):
    if path.startswith("cmd/silt/ui/") or "/testdata/" in path:
        return False  # built into the binary, or a test's input
    return path in TEXT_FILES or path.startswith(("website/", "docs/")) or path.endswith(".md")


def is_code(paths):
    return not paths or not all(is_text(p) for p in paths)


def changed(base, head):
    # --no-renames lists both ends of a move, so code moved into docs/ still counts as code.
    out = subprocess.run(["git", "diff", "--name-only", "--no-renames", "-z", base, head],
                         capture_output=True, text=True)
    return [p for p in out.stdout.split("\0") if p] if out.returncode == 0 else []


def self_test():
    cases = [
        (["website/index.html"], False),
        (["docs/OPERATING.md", "README.md", "netlify.toml"], False),
        (["website/index.html", "core/chain/chain.go"], True),
        ([".github/workflows/ci.yml"], True),
        (["cmd/silt/ui/index.html"], True),
        (["cmd/silt/ui/notes.md"], True),
        (["core/genesis/manifesto.txt"], True),
        (["core/x/testdata/a.md"], True),
        (["examples/try-a-local-network.sh"], True),
        (["website.go"], True),
        ([], True),
    ]
    bad = [(p, want) for p, want in cases if is_code(p) != want]
    if changed("no-such-commit", "HEAD"):
        bad.append("an unknown base must report no paths")
    for b in bad:
        print("wrong:", b, file=sys.stderr)
    print("self-test", "FAILED" if bad else "passed")
    return 1 if bad else 0


if __name__ == "__main__":
    if sys.argv[1:] == ["--self-test"]:
        sys.exit(self_test())
    paths = changed(*sys.argv[1:3]) if len(sys.argv) == 3 else []
    for p in paths:
        print(("text  " if is_text(p) else "code  ") + p, file=sys.stderr)
    print("code=" + ("true" if is_code(paths) else "false"))
