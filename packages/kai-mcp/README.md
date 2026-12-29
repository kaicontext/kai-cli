# kai-mcp

npm wrapper that downloads the [Kai](https://kaicontext.com) CLI and runs
`kai mcp serve`.

**The published version, 0.32.99, does not install.** Its download address no
longer exists, so it fails with HTTP 404. Install the CLI instead:

```bash
curl -sSL https://get.kaicontext.com | sh
claude mcp add kai -- kai mcp serve
```

If you added the wrapper before, remove it first:

```bash
claude mcp remove kai
```

Tools, the API key `kai_review` needs, and other MCP clients are covered in the
[MCP Server section](https://github.com/kaicontext/kai-cli#mcp-server) of the
main README.
