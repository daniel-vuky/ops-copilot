import type { CveZeroWireMark } from "../api/types";
import { zeroWireLink, zeroWireTooltip } from "./format";

/** ZeroWireChipProps feed the chip: the finding's Zero Wire mark, or null. */
export type ZeroWireChipProps = { mark: CveZeroWireMark | null };

/**
 * ZeroWireChip is the "Cloudflare Zero Wire" chip next to an advisory id
 * (ADR 0018 decision 11). It links to the briefing, in a new tab, only when
 * the slug matches the pattern; its tooltip is the briefing's title and
 * review date, as text. Nothing is shown for a finding with no mark.
 */
export function ZeroWireChip({ mark }: ZeroWireChipProps) {
  if (mark === null) {
    return null;
  }
  const href = zeroWireLink(mark.slug);
  const title = zeroWireTooltip(mark);
  if (href === null) {
    return (
      <span className="tag tag-agent oc-cve-chip" title={title}>
        Cloudflare Zero Wire
      </span>
    );
  }
  return (
    <a
      className="tag tag-agent oc-cve-chip"
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      title={title}
    >
      Cloudflare Zero Wire
    </a>
  );
}
