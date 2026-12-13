import { ClipboardCheck } from "lucide-react";
import { useRemovalRequests } from "@/api/removal-requests";

/**
 * The sidebar icon of the Review page. It carries a dot while files
 * wait for a decision, so the sidebar shows there is something to do.
 */
export default function ReviewIcon(props: {
  size?: number;
  strokeWidth?: number;
}) {
  const { data } = useRemovalRequests();
  const waiting = data?.pending ?? 0;
  return (
    <span
      style={{ position: "relative", display: "inline-flex", flexShrink: 0 }}
      title={waiting > 0 ? `${waiting} waiting for review` : undefined}
    >
      <ClipboardCheck {...props} />
      {waiting > 0 && (
        <span
          data-testid="review-waiting"
          aria-label={`${waiting} waiting for review`}
          style={{
            position: "absolute",
            top: -3,
            right: -4,
            width: 8,
            height: 8,
            borderRadius: "50%",
            background: "var(--color-warning)",
            border: "1.5px solid var(--color-bg-surface)",
          }}
        />
      )}
    </span>
  );
}
