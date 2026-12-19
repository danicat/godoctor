# GoDoctor Agent Rules

This workspace has the **GoDoctor** Go engineering MCP server and side-pane plugin installed (`open_godoctor`).

1. **Always pass this conversation's explicit workspace to `open_godoctor`**: Whenever calling `open_godoctor` or responding to a `[GoDoctor · Connect Workspace]` message from the side pane, pass this conversation's exact active workspace or linked Git worktree path as `workspace`, and forward any `bind_token` included in the message so an already-open side-pane tab binds in place. Never guess another repository path.
