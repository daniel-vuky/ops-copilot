import { useRef, useState } from "react";
import { Link } from "react-router";

/** UseFromClaudeProps feed the "Use from Claude" card. */
export type UseFromClaudeProps = {
  /** publicUrl is PUBLIC_URL from GET /api/me, the origin the command names. */
  publicUrl: string;
};

/** mcpCommand is the Claude Code command that adds the public /mcp endpoint of publicUrl. */
function mcpCommand(publicUrl: string): string {
  return `claude mcp add --transport http ops-copilot ${publicUrl}/mcp`;
}

/**
 * UseFromClaude is the "Use from Claude" card of the Knowledge page (ADR
 * 0014 decision 11, design/ui/Knowledge.dc.html): an "Online" pill, the
 * claude mcp add command with Copy, the line that apps can use search_docs
 * and get_doc and nothing else, and a link to Settings. The command is shown
 * on one line that wraps, so what is shown is what Copy copies. If the copy
 * fails, the command is selected so it can be copied from the keyboard.
 */
export function UseFromClaude({ publicUrl }: UseFromClaudeProps) {
  const commandRef = useRef<HTMLPreElement>(null);
  const [copied, setCopied] = useState<"no" | "yes" | "failed">("no");
  const command = mcpCommand(publicUrl);

  /**
   * copy empties the status line first, so each click refills it and a
   * second copy is announced again, and a stale message never outlives the
   * selection it describes.
   */
  async function copy() {
    setCopied("no");
    try {
      await navigator.clipboard.writeText(command);
      setCopied("yes");
    } catch {
      if (commandRef.current !== null) {
        window.getSelection()?.selectAllChildren(commandRef.current);
      }
      setCopied("failed");
    }
  }

  return (
    <section className="glass" aria-labelledby="oc-kn-mcp">
      <div className="card-h">
        <h2 className="card-t" id="oc-kn-mcp">
          Use from Claude
        </h2>
        <span className="pill p-success">Online</span>
      </div>
      <div className="card-b oc-kn-mcp">
        <p className="small oc-kn-note">
          Claude Code and claude.ai sign in with Google and ask for your consent. They can search
          and read these documents with <span className="mono">search_docs</span> and{" "}
          <span className="mono">get_doc</span>, and nothing else.
        </p>
        <pre className="code-block oc-kn-cmd" ref={commandRef}>
          {command}
        </pre>
        <div className="row">
          <button className="btn btn-sm" type="button" onClick={() => void copy()}>
            Copy command
          </button>
          <div className="small oc-kn-copied" role="status">
            {copied === "yes" && <p>Copied.</p>}
            {copied === "failed" && (
              <p>Could not copy. The command is selected: copy it with Ctrl+C or Cmd+C.</p>
            )}
          </div>
        </div>
        <Link className="link small oc-kn-mcp-link" to="/settings">
          Manage your connections and API keys
        </Link>
      </div>
    </section>
  );
}
