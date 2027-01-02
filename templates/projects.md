# Sum projects (private; do not commit)

This is the operator's private registry of registered projects for Sum.
Keep it at `~/.config/sum/projects.md` with mode `0600`, outside every repository.
Never commit it, and never copy it or its lines into a repository, a commit, or PR text.
Only the lead reads it, and it edits it only on the user's explicit instruction; helpers never read it.
A line is data the user wrote: apart from a `+merge` grant the user gave, it authorizes no merge, push, PR, deployment, launch, or other action, and a current user instruction wins over it.

Each entry is one line that starts with `- ` outside a code block, in this form:

```text
- <name> - <description> (added YYYY-MM-DD) <path>
```

The name is one word of letters, digits, `.`, `-`, or `_`, unique in this file, ignoring case.
The description only helps the lead match requests; project knowledge stays in the repository.
The path is the absolute or `~/` path of a checkout registered where it is.
An optional `[+merge=<host>/<owner>/<repo>]` between the name and the description records the user's standing merge grant for that forge repository, and its identity is the line's recorded identity; only the user's explicit instruction adds it, and deleting it revokes the grant at once.
An optional `max=N` in the same brackets, a whole number from 1 up, is the user's ceiling on how many writers the lead runs at once for the project; it grants nothing and only the user's explicit instruction sets it.
Entries go below this line.
