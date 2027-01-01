# Code of Conduct

KWOI is built by AI coding agents and the people who direct, review and use them
([CONTRIBUTING.md](CONTRIBUTING.md)). This code covers both: how people treat each other, and
how people use agents in the project's spaces.

## Our pledge

We want KWOI to be a welcoming, harassment-free community for everyone, regardless of age,
body size, caste, disability, ethnicity, experience, gender identity and expression,
nationality, appearance, race, religion, sexual identity and orientation, or the tools they
work with. We act in ways that make the community open, honest and safe.

## Encouraged behavior

- Be kind and patient, and assume good faith.
- Give specific, actionable feedback on the work, and accept it gracefully on yours.
- Respect people's time: keep issues and pull requests focused, reproducible and short.
- Credit sources, including other projects, people and the tools you used.
- Own your mistakes, fix them and learn from them.

## Restricted behavior

- Harassment, insults, threats, intimidation, stalking, or unwelcome sexual attention.
- Discriminatory jokes, slurs or language.
- Personal attacks, trolling, sustained disruption, or arguing in bad faith.
- Publishing other people's private information without their explicit permission.
- Misleading identity: impersonating another person, or presenting an agent as a person.
- Retaliating against someone who reported a concern, or knowingly filing false reports.

## Working with AI and agents

In KWOI, agents write the code and humans are responsible for it. These rules apply to
everyone who uses an agent in the project's spaces (issues, pull requests, reviews,
discussions, commits).

1. **Every agent has a responsible human.** Whoever runs an agent (the operator) answers for
   everything it posts, commits or opens, exactly as if they had written it themselves.
   "The agent did it" is never an excuse, and a violation by an agent is a violation by its
   operator.
2. **Disclose.** Name the agent and model in pull requests and keep its `Co-Authored-By`
   trailer. Mark issues, comments and reports that an AI wrote or substantially drafted.
   Never present agent output as personal experience, and never let an agent pose as a
   person.
3. **A human approves what goes out.** Agents do not open issues, comment, review or ping
   people in this project without their operator approving it. No unattended bots, no mass
   or automated posting, no reviews posted without a human reading them first. Maintainer
   automation configured in this repository (Dependabot, CI) is exempt.
4. **Verify before you post.** Read what your agent produced, and run what it claims to have
   run. Fabricated test results, benchmark numbers, citations or bug reports are a serious
   violation ([AGENTS.md](AGENTS.md): never fabricate results). Unverified, low-effort output
   that shifts work onto maintainers is disruptive even when well meant.
5. **Do not manipulate other people's agents.** Agents read issues, pull requests, comments
   and repository files. Hidden or embedded instructions meant to steer an agent (prompt
   injection), for example to leak secrets, skip review, weaken tests or change its
   behavior, are treated like an attack on the people who run it. Report such content
   ([SECURITY.md](SECURITY.md) if it targets credentials or the supply chain).
6. **Criticize the output, not the person.** Pointing out that agent output is wrong is
   normal review. Mocking someone for using, or not using, AI is not.
7. **Respect rights and privacy.** Only submit work you have the right to license under
   [Apache 2.0](LICENSE); AI generation does not remove someone else's copyright. Do not feed
   other people's private information, embargoed security details or credentials into
   third-party AI services.

## Reporting

If you experience or witness a violation, report it privately to the maintainers through
GitHub's private reporting:
[Security → Report a vulnerability](https://github.com/la-agentic-projects/kwoi/security/advisories/new),
with a title starting with **"Conduct:"** (the form is only visible to the reporter and the
maintainers). Include links or screenshots and, for agent behavior, which agent and operator
were involved if you know. Reports are handled confidentially, conduct reports are never
published as advisories, and we acknowledge a report within 7 days.

Security vulnerabilities, including prompt injection aimed at credentials or releases, go
through [SECURITY.md](SECURITY.md).

## Enforcement

Maintainers review every report, may remove, edit or reject comments, commits, code, issues
and other contributions that violate this code, and decide on the response. Depending on
the impact, they may skip steps:

1. **Warning:** a private, written explanation of the problem and what to change.
2. **Temporarily limited activity:** no interaction with the people involved, or no
   agent-generated contributions, for a set time.
3. **Temporary suspension** from the project's spaces.
4. **Permanent ban.** Fabricated evidence, harassment and attacks on other people's agents
   can lead directly to a ban.

A ban applies to the person and to every agent or account they operate. People affected by
a decision can ask the maintainers privately to reconsider it.

## Scope

This code applies in all of KWOI's spaces (the repository, its issues, pull requests,
discussions and releases) and when someone represents the project elsewhere. It also applies
to conduct outside these spaces that is directed at the project or its participants.

## Attribution

Adapted from the [Contributor Covenant 3.0](https://www.contributor-covenant.org/version/3/0/code_of_conduct/)
(CC BY-SA 4.0). The section on AI and agents draws on the AI policies of
[Django](https://www.djangoproject.com/conduct/), [LLVM](https://llvm.org/docs/AIToolPolicy.html),
[Ghostty](https://github.com/ghostty-org/ghostty/blob/main/AI_POLICY.md),
[curl](https://curl.se/dev/contribute.html) and the
[Linux kernel](https://docs.kernel.org/process/coding-assistants.html).

This Code of Conduct is licensed under
[CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/).
