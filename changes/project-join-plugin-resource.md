---
section: fixes
group: Projects
---
- **Joining a project that holds a plugin resource works.** It failed with "this App is managed by its project", and so did adding an agent to such a project. A join that fails part-way no longer leaves an App or credential behind (Enterprise).
