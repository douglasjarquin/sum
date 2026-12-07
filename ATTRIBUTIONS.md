# Attributions

I am building sum for myself, to the highest standard I can achieve. I am not trying to grow a user base for it, and I would rather you use the projects below than adopt sum. They shaped this project in concrete ways and deserve the credit. Please explore them, use the ones that fit your work, and support their maintainers.

This page distinguishes conceptual inspiration, direct dependency, adapted code, historical lineage, and integrations still being evaluated. Replacing a dependency later does not erase the credit recorded here. It supplements, and never replaces, the license and source notices carried alongside any copied material.

The native instruction package uses installed HC commands directly and bundles no HC runtime.
The separate optional Go application uses [Bubble Tea](https://github.com/charmbracelet/bubbletea), [Bubbles](https://github.com/charmbracelet/bubbles), [Lip Gloss](https://github.com/charmbracelet/lipgloss), and [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite).
Its experimental engine sidecar uses the [Pi SDK](https://github.com/earendil-works/pi) and [TypeBox](https://github.com/sinclairzx81/typebox); their licenses remain with their distributions.
Descriptions of removed integrations below preserve historical credit rather than promise current capabilities.
The retained evidence publisher keeps its adjacent source attribution and license notices.

## Where sum comes from

**[Firstmate](https://github.com/kunchenguid/firstmate)** is the origin of **the agent-distro concept that inspired sum**: an ordinary coding harness, portable instructions/skills/helpers, and one liaison coordinating workers. That shape is sum's lineage, not a claim that Firstmate invented agent orchestration generally. If the idea of one coordinator delegating to disposable workers appeals to you, try Firstmate itself first.

**[Consigliere](https://github.com/douglasjarquin/consigliere)** was the author's own earlier, Firstmate-derived experiment: delegation conventions and the light mafia identity earlier versions used came from there. It is respectful lineage, not a story about something that didn't work.

## Terminal and session runtime

**[Herdr core](https://github.com/herdrdev/herdr-core)** ([site](https://herdr.dev/)) supplies the upstream HC terminal runtime used directly through its installed CLI.
HC owns terminal processes, while Git owns Sum's isolated worktrees.
The legacy runtime bundled HC 0.1.14; the current instruction package bundles no HC artifact.

**[Herdr Mesh](https://github.com/runchr-works/herdr-mesh)** supplied the early concrete MCP bridge and shared pane/agent tool surface.
That historical credit remains after retirement of Sum's custom terminal MCP and bridge in favor of upstream HC.

**[Unpeel](https://unpeel.com/)** is a conceptual inspiration for **MCP pane/session management** and cross-harness coordination — not a claim that any implementation here was copied from it. Worth exploring if you want a more general take on coordinating multiple harnesses through MCP.

**[Solo](https://soloterm.com/)** ([meta-harness explanation](https://soloterm.com/blog/the-agentic-metaharness)) is where the **meta-harness framing** sum uses comes from, along with wakeups, presets, handoffs, selective context, environment awareness, and visibility as ideas worth having regardless of which terminal you run them in. If you want a polished desktop application built around this idea rather than a small CLI helper, Solo is that product.

**[Delta](https://delta.dev/)** shaped how sum thinks about durable, thread-centered work: keeping the conversation and code context attached to a unit of work, and carrying that through handoff and review.

**[Oh My Pi](https://github.com/can1357/oh-my-pi#09--unapologetically-native-even-on-windows)** is the inspiration behind sum's preference for **builtins and reducing avoidable process boundaries** — running logic in-process instead of shelling out where it is practical to do so. This is inspiration, not a claim of an identical architecture or of matching benchmark results.

## Provider quota and evidence

**[quota-axi](https://github.com/kunchenguid/quota-axi)** shaped how sum thinks about provider evidence: freshness and uncertainty made explicit, compact output, and separating collection from policy. It is also the original dependency and inspiration for the author's independent Go sister project, **[Remainder](https://github.com/douglasjarquin/remainder)**. Legacy Sum and Pinchos consumed Remainder independently; the current instruction package has no quota runtime. Credit to quota-axi stands on its own, without an unmeasured performance comparison.

## Verification and evidence

**[Atlas verification example](https://github.com/poteto/verification-skill-example/blob/main/.cursor/skills/verify-atlas/SKILL.md)** demonstrates feature-driven, real-user-path verification backed by observable evidence — the pattern sum's own verification skills follow. It is one worked example, not a supplied universal recorder or driver.

**[Cursor pstack skills](https://github.com/cursor/plugins/tree/main/pstack/skills)**, in particular [create-verification-skill](https://github.com/cursor/plugins/blob/main/pstack/skills/create-verification-skill/SKILL.md) and [maintain-verification-skill](https://github.com/cursor/plugins/blob/main/pstack/skills/maintain-verification-skill/SKILL.md), shaped how sum creates and maintains project verification contracts and feature maps, and how it selects useful upstream skills at all. Individual imported-source attribution is added here as specific skill imports actually land.

The shared engineering principles reference is authored for sum and builds on these existing Sum verification and delivery contracts rather than copying an external policy document.

**[before-and-after](https://github.com/vercel-labs/before-and-after)** shaped how sum presents and publishes before/after media in a pull request — the presentation and publication step, distinct from the capture itself. Any adapted material keeps its original notices.

## Code exploration

**[codegraph](https://github.com/colbymchenry/codegraph)** provides the structural code context and worktree-local graph exploration a task checkout gets its own index of when the coordinator requests one. That pinned-binary, per-checkout-index integration belongs to the removed runtime.

## Verification companions

**[MADE](https://github.com/douglasjarquin/made)** is the author's existing, independent candidate-bound verification and review companion. It is a separate project with its own relationship to No Mistakes; sum does not conflate the two.

## Bot deployment

**[Grok Ship](https://github.com/kunchenguid/grok-ship)** and the [Firstmate Grok Bot template](https://x.ai/bot/__4FfrkUdvpdMk6-LKg5r) showed that an agent distro can be a native Grok Bot recipe rather than a helper binding.
The live Sum recipe is `grok-bots/sum/` and is not that URL.
The live Square recipe is `grok-bots/square/`.
The historical reference stays.

**[Grok Ship Steward](https://github.com/douglasjarquin/grok-ship-steward)** inspired square, sum's scoped backup/recovery stewardship companion. Any upstream credit Grok Ship Steward itself carries is retained where its material is adapted.

## Tooling and supporting ecosystem

**[mise](https://mise.jdx.dev/)** underlies sum's tool/version/task setup and its portable verification foundations.

**[herdr-mirror](https://github.com/nikok6/herdr-mirror)** was evaluated as a related remote-visibility reference during remote planning. It is labeled evaluated, not installed: sum does not depend on it.

Beyond the named projects above, sum also rests on the broader Agent Skills convention, Git, and the coding harnesses it launches — none of them sum's own work, all of them worth understanding on their own terms.

## Coordinator durability notes

The decision ledger, action log, and auto / draft / gated tiers under the separately preserved `grok-bots/sum/` product follow patterns described in public writing about long-running personal agents, including [Agentic AI as Personal Staff](https://clawrxiv.io/abs/2603.00171) and Anthropic's notes on [effective agents](https://www.anthropic.com/engineering/building-effective-agents) and [evals](https://www.anthropic.com/engineering/demystifying-evals-for-ai-agents). No text was copied from those pages. They are inspiration for the procedure, not a dependency.

## The four you'll see most

If you read nothing else on this page: **Firstmate** shaped the agent-distro concept, **Oh My Pi** shaped the preference for builtins, **Solo** shaped the meta-harness framing, and **Unpeel** shaped MCP pane/session management. Go look at all four.
