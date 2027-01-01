---
section: upgrade
group: Coding agents
---
- **Calls of GitHub Copilot CLI and Gemini CLI count for the new built-in agent types `copilot` and `gemini_cli`** (TAS-117). If you added an agent type of your own for one of them, it gets no more calls: set its version rules on the built-in type, and assign its policies there.
