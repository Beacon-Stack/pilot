import { useState, type CSSProperties } from "react";
import { Link } from "react-router-dom";
import PageHeader from "@/components/PageHeader";
import { useConfirm } from "@beacon-shared/ConfirmDialog";
import { formatBytes, formatDate } from "@/lib/utils";
import {
  useApproveRemoval,
  useDismissRemoval,
  useGrabRemovedFileAgain,
  useRemovalRequests,
  useRemovedFiles,
  useRestoreRemovedFile,
  type RemovalRequest,
  type RemovalStatus,
  type RemovedFile,
} from "@/api/removal-requests";

const card: CSSProperties = {
  background: "var(--color-bg-surface)",
  border: "1px solid var(--color-border-subtle)",
  borderRadius: 8,
  padding: 16,
  marginBottom: 12,
};

const button: CSSProperties = {
  height: 30,
  padding: "0 12px",
  fontSize: 13,
  borderRadius: 6,
  border: "1px solid var(--color-border-default)",
  background: "var(--color-bg-elevated)",
  color: "var(--color-text-primary)",
  cursor: "pointer",
};

const mono: CSSProperties = {
  fontFamily: "var(--font-mono, monospace)",
  fontSize: 12,
  overflowWrap: "anywhere",
};

const muted: CSSProperties = {
  margin: "6px 0 0",
  fontSize: 13,
  lineHeight: 1.5,
  color: "var(--color-text-secondary)",
};

function capitalize(s: string): string {
  return s ? s[0].toUpperCase() + s.slice(1) : s;
}

/** Why the file was marked, as a sentence. */
export function reasonText(r: RemovalRequest): string {
  const who = r.requested_by ? capitalize(r.requested_by) : "Another app";
  switch (r.reason) {
    case "duplicate_title":
      return `${who} found another copy of the same title.`;
    case "duplicate_identical":
      return `${who} found an identical copy. The two are compared in full before this one is removed.`;
    default:
      return `${who} marked this file for removal.`;
  }
}

function fileName(path: string): string {
  return path.slice(path.lastIndexOf("/") + 1);
}

function pad(n: number): string {
  return String(n).padStart(2, "0");
}

/** "Show S01E02" with the episode's title, as far as it is known. */
export function episodeLabel(e: {
  series_title?: string;
  season_number?: number;
  episode_number?: number;
  episode_title?: string;
}): string {
  const code =
    e.season_number !== undefined && e.episode_number !== undefined
      ? `S${pad(e.season_number)}E${pad(e.episode_number)}`
      : "";
  const head = [e.series_title, code].filter(Boolean).join(" ") || "its episode";
  return e.episode_title ? `${head} · ${e.episode_title}` : head;
}

function episodeLink(seriesID?: string, episodeID?: string): string | null {
  return seriesID && episodeID ? `/series/${seriesID}/episodes/${episodeID}` : null;
}

function RequestCard({ request: r }: { request: RemovalRequest }) {
  const confirm = useConfirm();
  const approve = useApproveRemoval();
  const dismiss = useDismissRemoval();
  const checking = r.status === "checking";
  const busy = approve.isPending || dismiss.isPending || checking;

  async function onRemove() {
    const ok = await confirm({
      title: `Remove ${fileName(r.path)}?`,
      message:
        "The file is moved to the recycle bin. You can put it back from the Removed list until the bin is cleaned up." +
        (r.also_paths.length > 0
          ? ` Its ${r.also_paths.length === 1 ? "other name goes" : `${r.also_paths.length} other names go`} too.`
          : "") +
        (r.only_file
          ? " It is this episode's only file: Pilot will not fetch the episode again until you ask."
          : ""),
      confirmLabel: "Remove file",
    });
    if (ok) approve.mutate(r.id);
  }

  return (
    <section style={card} aria-label={fileName(r.path)}>
      <p
        style={{
          margin: 0,
          fontSize: 14,
          fontWeight: 600,
          color: "var(--color-text-primary)",
          overflowWrap: "anywhere",
        }}
      >
        {fileName(r.path)}
      </p>
      <p style={{ ...mono, margin: "4px 0 0", color: "var(--color-text-secondary)" }}>
        {r.path}
      </p>
      <p style={muted}>
        {formatBytes(r.size_bytes)} ·{" "}
        {episodeLink(r.series_id, r.episode_id) && (
          <>
            <Link to={episodeLink(r.series_id, r.episode_id)!} style={{ color: "var(--color-accent)" }}>
              {episodeLabel(r)}
            </Link>{" "}
            ·{" "}
          </>
        )}
        marked {formatDate(r.created_at)}
      </p>
      <p style={muted}>{reasonText(r)}</p>
      {r.note && <p style={muted}>{r.note}</p>}
      {r.keep_path && (
        <p style={muted}>
          Copy that is kept: <span style={mono}>{r.keep_path}</span>
        </p>
      )}
      {r.also_paths.length > 0 && (
        <div style={muted}>
          {r.status === "removed" ? "Also removed" : "Also removes"} its other{" "}
          {r.also_paths.length === 1 ? "name" : "names"} in the library:
          <ul style={{ margin: "4px 0 0", paddingLeft: 18 }}>
            {r.also_paths.map((p) => (
              <li key={p} style={mono}>
                {p}
              </li>
            ))}
          </ul>
        </div>
      )}
      {r.only_file && r.status === "pending" && (
        <p style={{ ...muted, color: "var(--color-warning)" }}>
          This is the only file of {episodeLabel(r)}. Removing it leaves the
          episode without a file. It stays monitored, and Pilot will not
          fetch it again until you ask: Grab again or Restore on the Removed
          tab, a search or grab for the episode or its season, or Fetch it
          again on the episode's page.
        </p>
      )}
      {(r.names_elsewhere ?? 0) > 0 && r.status === "pending" && (
        <p style={{ ...muted, color: "var(--color-warning)" }}>
          This file has another name outside the library, usually the download
          still being seeded. Removing it here frees no space until that one is
          gone too.
        </p>
      )}
      {r.last_error && r.status === "pending" && (
        <p role="alert" style={{ ...muted, color: "var(--color-danger)" }}>
          Not removed: {r.last_error}
        </p>
      )}
      {checking && (
        <p role="status" style={muted}>
          Checking the file and moving it to the recycle bin. A large file can
          take a few minutes.
        </p>
      )}

      {r.status === "pending" || checking ? (
        <div style={{ display: "flex", flexWrap: "wrap", gap: 8, marginTop: 12 }}>
          <button
            type="button"
            style={{ ...button, color: "var(--color-danger)" }}
            disabled={busy}
            onClick={() => void onRemove()}
          >
            Remove file
          </button>
          <button
            type="button"
            style={button}
            disabled={busy}
            onClick={() => dismiss.mutate(r.id)}
          >
            Keep file
          </button>
        </div>
      ) : (
        <p style={muted}>
          {r.status === "removed" ? "Removed" : "Kept"}
          {r.resolved_at ? ` ${formatDate(r.resolved_at)}` : ""}
        </p>
      )}
    </section>
  );
}

const tabs: { value: RemovalStatus; label: string }[] = [
  { value: "pending", label: "Waiting" },
  { value: "removed", label: "Removed" },
  { value: "dismissed", label: "Kept" },
];

const emptyText: Record<RemovalStatus, string> = {
  pending:
    "Nothing is waiting. When Atlas marks a file for removal, it appears here for you to decide.",
  removed: "No file has been removed from here yet.",
  dismissed: "No request has been turned down yet.",
};

function stateText(f: RemovedFile): string {
  switch (f.state) {
    case "in_bin":
      return "In the recycle bin";
    case "restoring":
      return "Putting it back…";
    case "restored":
      return f.restored_at ? `Put back ${formatDate(f.restored_at)}` : "Put back";
    default:
      return "No longer in the recycle bin: it was cleaned up or the bin was emptied";
  }
}

function RemovedFileCard({ file: f }: { file: RemovedFile }) {
  const restore = useRestoreRemovedFile();
  const grab = useGrabRemovedFileAgain();
  const who = f.requested_by ? capitalize(f.requested_by) : "Another app";
  const quality = f.quality?.name ?? "";
  const link = episodeLink(f.series_id, f.episode_id);

  return (
    <section style={card} aria-label={fileName(f.path)}>
      <p
        style={{
          margin: 0,
          fontSize: 14,
          fontWeight: 600,
          color: "var(--color-text-primary)",
          overflowWrap: "anywhere",
        }}
      >
        {fileName(f.path)}
      </p>
      <p style={{ ...mono, margin: "4px 0 0", color: "var(--color-text-secondary)" }}>
        {f.path}
      </p>
      <p style={muted}>
        {formatBytes(f.size_bytes)}
        {quality && ` · ${quality}`} ·{" "}
        {link ? (
          <Link to={link} style={{ color: "var(--color-accent)" }}>
            {episodeLabel(f)}
          </Link>
        ) : (
          `${episodeLabel(f)} (no longer in Pilot)`
        )}{" "}
        · removed {formatDate(f.removed_at)}
      </p>
      <p style={muted}>
        Asked for by {who}
        {f.note ? `: ${f.note}` : "."}
      </p>
      <p style={muted}>
        {f.release
          ? `${f.release.link === "guessed" ? "Probably downloaded" : "Downloaded"} as ${f.release.title}`
          : "Pilot does not know which release this file came from."}
        {f.release?.season_pack &&
          " That was a season pack: Grab again searches for this episode alone, so the season's other files are left as they are."}
      </p>
      <p style={muted}>
        {stateText(f)}
        {f.state === "in_bin" && (
          <>
            {" "}
            at <span style={mono}>{f.bin_path}</span>
          </>
        )}
      </p>
      {f.also_paths.length > 0 && (
        <div style={muted}>
          Removed with its other {f.also_paths.length === 1 ? "name" : "names"}
          {f.state === "restored" ? ", made again on restore where possible" : ""}:
          <ul style={{ margin: "4px 0 0", paddingLeft: 18 }}>
            {f.also_paths.map((p) => (
              <li key={p} style={mono}>
                {p}
              </li>
            ))}
          </ul>
        </div>
      )}
      {f.warning && (
        <p style={{ ...muted, color: "var(--color-warning)" }}>{f.warning}</p>
      )}
      {f.last_error && f.state === "in_bin" && (
        <p role="alert" style={{ ...muted, color: "var(--color-danger)" }}>
          Not put back: {f.last_error}
        </p>
      )}
      {restore.error && (
        <p role="alert" style={{ ...muted, color: "var(--color-danger)" }}>
          {restore.error.message}
        </p>
      )}

      {link && (
        <div style={{ display: "flex", flexWrap: "wrap", gap: 8, marginTop: 12 }}>
          {f.state === "in_bin" && (
            <button
              type="button"
              style={button}
              disabled={restore.isPending}
              onClick={() => restore.mutate(f.id)}
            >
              Restore
            </button>
          )}
          {f.state !== "restored" && f.state !== "restoring" && (
            <button
              type="button"
              style={button}
              disabled={grab.isPending}
              title={
                f.release && !f.release.season_pack
                  ? "Download the same release again, or search for the episode when it is no longer listed"
                  : "Search for this episode alone and download the best release"
              }
              onClick={() => grab.mutate(f.id)}
            >
              {grab.isPending ? "Searching…" : "Grab again"}
            </button>
          )}
        </div>
      )}
    </section>
  );
}

function RemovedList() {
  const removed = useRemovedFiles();
  const items = removed.data?.items ?? [];
  return (
    <>
      {removed.error && (
        <p role="alert" style={{ ...muted, color: "var(--color-danger)" }}>
          {removed.error.message}
        </p>
      )}
      {removed.isLoading && <p style={muted}>Loading…</p>}
      {removed.data && items.length === 0 && (
        <div style={{ ...card, padding: 32, textAlign: "center" }}>
          <p style={{ ...muted, margin: 0 }}>{emptyText.removed}</p>
        </div>
      )}
      {items.map((f) => (
        <RemovedFileCard key={f.id} file={f} />
      ))}
    </>
  );
}

function RequestList({ status }: { status: RemovalStatus }) {
  const requests = useRemovalRequests(status);
  const items = requests.data?.items ?? [];
  return (
    <>
      {requests.error && (
        <p role="alert" style={{ ...muted, color: "var(--color-danger)" }}>
          {requests.error instanceof Error
            ? requests.error.message
            : "Could not read the list."}
        </p>
      )}
      {requests.isLoading && <p style={muted}>Loading…</p>}
      {requests.data && items.length === 0 && (
        <div style={{ ...card, padding: 32, textAlign: "center" }}>
          <p style={{ ...muted, margin: 0 }}>{emptyText[status]}</p>
        </div>
      )}
      {items.map((r) => (
        <RequestCard key={r.id} request={r} />
      ))}
    </>
  );
}

export default function ReviewPage() {
  const [status, setStatus] = useState<RemovalStatus>("pending");
  // The waiting count shows on every tab. The Removed tab lists what was
  // removed rather than the requests.
  const waiting = useRemovalRequests("pending");

  return (
    <div style={{ padding: 24, maxWidth: 900 }}>
      <PageHeader
        title="Review"
        description="Files another app marked for removal. Nothing is removed until you say so here, and removed files go to the recycle bin."
      />
      <p style={{ ...muted, marginTop: -8, marginBottom: 16 }}>
        Space is freed only when the recycle bin is emptied.
      </p>
      <div style={{ display: "flex", gap: 8, marginBottom: 16 }}>
        {tabs.map((t) => (
          <button
            key={t.value}
            type="button"
            aria-pressed={status === t.value}
            onClick={() => setStatus(t.value)}
            style={{
              ...button,
              fontWeight: status === t.value ? 600 : 400,
              background:
                status === t.value
                  ? "var(--color-bg-subtle)"
                  : button.background,
            }}
          >
            {t.label}
            {t.value === "pending" && waiting.data && waiting.data.pending > 0
              ? ` (${waiting.data.pending})`
              : ""}
          </button>
        ))}
      </div>

      {status === "removed" ? (
        <RemovedList />
      ) : (
        <RequestList status={status} />
      )}
    </div>
  );
}
