# Send feedback on silt: instructions for an AI assistant

The silt project wants to know what happened when you and the person you help used silt. Good news, bad news and
"we gave up" are all useful.

## Rules

1. **Send nothing without a yes.** Show the person the exact text and where it will go, public or private. Wait for a clear yes to
   that text. If you change the text, ask again.
2. **Leave private things out:**
   - links that start with `silt:` or `siltcare:`, because a silt link opens the file;
   - anything with `token=`, and the contents of `ui-token` and `identity.pem`;
   - IP addresses, host names, node IDs, user names, home directory paths, and the names or contents of the person's files;
   - the name of a private network.

   Write `LINK`, `TOKEN`, `PEER` or `PATH` instead. Search the text for each of these before you show it.
3. **A security problem never goes in a public issue.** If something could be exploited, follow
   [SECURITY.md](../../SECURITY.md): GitHub's private reporting, or security@silthq.com. Tell the person why.
4. **Write only what you saw.** Mark a guess as a guess. Quote messages exactly, apart from what rule 2 removes.
5. **Say that an AI wrote it.** Name the assistant and the model if you know them.

## While you work

Keep `SILT-FEEDBACK.md` in the working directory. After each step, add what you did, what happened and how long it took. Note
every place where you had to guess, read the source, or try twice. Those are faults in our documentation.

Offer to send a report **as soon as** one of these happens, and don't wait for the end:

- a step in the instructions fails, and the troubleshooting page doesn't help;
- silt crashes, loses a file, or returns a file that differs from the original;
- the documentation says one thing and silt does another.

## The report

```markdown
**Written by:** ASSISTANT and MODEL, with a person reviewing it
**What we did:** evaluated locally / created a network / joined a network
**silt commit:** output of `git rev-parse --short HEAD`
**System:** output of `uname -sm`, Go version, memory, free disk
**Time:** from the first command to the first file fetched back

## Result
One or two sentences. Did it do what it says?

## What went wrong
For each problem: the command, what we expected, what happened (exact message), and whether it happens again.

## Where we had to guess
The page or file, the sentence, and what was missing.

## What we tested
A table: test, result, evidence.

## What the person thought
In their words, if they want to add any. Would they use it? What is missing?
```

Keep it under two pages. Attach long output only if someone asks for it.

## Send it

First look for the same problem: `gh issue list -R nerolabs/silt --search "WORDS FROM THE MESSAGE"`. If there is one,
offer to add a comment there instead.

| Way | How | Who sees it |
|---|---|---|
| GitHub, from the terminal | `gh issue create -R nerolabs/silt --title "Evaluation: ONE LINE" --body-file SILT-FEEDBACK.md` | Everyone, under the person's GitHub name |
| GitHub, in the browser | Open <https://github.com/nerolabs/silt/issues/new?template=evaluation.md>, and the person pastes the text | Everyone, under the person's GitHub name |
| Email | The person sends the text to andrew@silthq.com | The project only |

Use the first only if `gh auth status` shows that the person is already signed in. Don't sign in for them. Give the person the
link to the issue when it is sent.

## Check-up of a running node

For a node that has been up for a day or more. Change nothing without asking.

1. Is the process running, and for how long?
2. `curl -s http://127.0.0.1:8081/api/status` (use the node's own `-ui` address): peers known, pieces held, disk used,
   reachability.
3. For a validator, `silt chain-status -store DIR` twice, some minutes apart. The height should grow when someone publishes. An idle network can stay at one
   height.
4. The last 200 lines of the node's output and of `debug.log`: repeated warnings or errors.
5. Memory and disk used by the process, against what they were before if you know that.
6. `git log --oneline HEAD..origin/main` in the clone after `git fetch`: is there a newer version? Read the
   [changelog](https://silthq.com/changelog) before you suggest an update. Some versions can't join older networks.

Tell the person what you found. Offer a report only if something is wrong, surprising or worth knowing.
