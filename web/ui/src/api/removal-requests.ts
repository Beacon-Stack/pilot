import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { apiFetch } from "./client";

/** pending includes the ones being checked when listing. */
export type RemovalStatus = "pending" | "removed" | "dismissed";

/** Mirrors removalRequestBody in internal/api/v1/removal_requests.go. */
export interface RemovalRequest {
  id: string;
  path: string;
  size_bytes: number;
  reason: "duplicate_title" | "duplicate_identical" | "other";
  note?: string;
  /** The copy that is kept, when this file is a duplicate. */
  keep_path?: string;
  /** Other names of the file (hard links) inside the libraries, removed with it. */
  also_paths: string[];
  /** The app that marked it, such as "atlas". */
  requested_by?: string;
  /** checking: approved, and being checked and moved to the recycle bin. */
  status: RemovalStatus | "checking";
  /** Why the last attempt to remove it left it alone. */
  last_error?: string;
  created_at: string;
  resolved_at?: string;
  episode_file_id?: string;
  episode_id?: string;
  series_id?: string;
  series_title?: string;
  season_number?: number;
  episode_number?: number;
  episode_title?: string;
  /** It is the episode's one file. */
  only_file: boolean;
  /** How many names the file has on disk (hard links). */
  link_count?: number;
  /**
   * Names of the file the request does not remove (link_count - 1 -
   * also_paths), usually the download still being seeded. Above 0,
   * removing it frees no space until those are gone too.
   */
  names_elsewhere?: number;
  /** The record of the removed file, once removed. */
  removed_file_id?: string;
}

interface RemovalRequestList {
  items: RemovalRequest[];
  /** How many wait for a decision, whatever status was asked for. */
  pending: number;
}

export function useRemovalRequests(status: RemovalStatus = "pending") {
  return useQuery({
    queryKey: ["removal-requests", status],
    queryFn: () =>
      apiFetch<RemovalRequestList>(`/removal-requests?status=${status}`),
    // Another app adds to this list; look again now and then, and often
    // while a file is being removed.
    refetchInterval: (query) =>
      query.state.data?.items.some((r) => r.status === "checking")
        ? 2_000
        : 60_000,
  });
}

/** Moves the file to the recycle bin. The work goes on after the answer. */
export function useApproveRemoval() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      apiFetch<RemovalRequest>(`/removal-requests/${id}/remove`, {
        method: "POST",
      }),
    // A refusal changes the request too (it records why), so refresh either way.
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["removal-requests"] });
      qc.invalidateQueries({ queryKey: ["removed-files"] });
    },
  });
}

/** Closes the request and keeps the file. */
export function useDismissRemoval() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      apiFetch<RemovalRequest>(`/removal-requests/${id}/dismiss`, {
        method: "POST",
      }),
    onSettled: () => qc.invalidateQueries({ queryKey: ["removal-requests"] }),
  });
}

/** Mirrors removedFileBody in internal/api/v1/removal_requests.go. */
export interface RemovedFile {
  id: string;
  removal_request_id?: string;
  /** Where the file was. */
  path: string;
  /** Other names of the file (hard links) removed with it. */
  also_paths: string[];
  /** What could not be done to the other names, on removal or restore. */
  warning?: string;
  size_bytes: number;
  /** Empty once the series is deleted from Pilot. */
  series_id?: string;
  /** Empty once the episode is deleted from Pilot. */
  episode_id?: string;
  series_title?: string;
  season_number: number;
  episode_number: number;
  episode_title?: string;
  quality?: { resolution?: string; source?: string; codec?: string; hdr?: string; name?: string };
  /** Where it went in the recycle bin. */
  bin_path: string;
  removed_at: string;
  requested_by?: string;
  reason?: string;
  note?: string;
  /** gone: no longer in the recycle bin (cleaned up or emptied). */
  state: "in_bin" | "restoring" | "restored" | "gone";
  restored_at?: string;
  /** Why the last attempt to put it back failed. */
  last_error?: string;
  release?: {
    /**
     * guessed: the last finished download of the episode, or of a season
     * pack of its season, before the file arrived.
     */
    link: "recorded" | "guessed";
    grab_id?: string;
    title: string;
    guid?: string;
    indexer_id?: string;
    protocol?: string;
    size?: number;
    client_item_id?: string;
    /**
     * The release held a whole season. Grab again never grabs it again
     * for one episode: it searches for that episode alone.
     */
    season_pack: boolean;
  };
}

export function useRemovedFiles(enabled = true) {
  return useQuery({
    queryKey: ["removed-files"],
    queryFn: () => apiFetch<{ items: RemovedFile[] }>("/removed-files"),
    enabled,
    refetchInterval: (query) =>
      query.state.data?.items.some((f) => f.state === "restoring")
        ? 2_000
        : false,
  });
}

/** Moves a removed file back from the recycle bin. */
export function useRestoreRemovedFile() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      apiFetch<RemovedFile>(`/removed-files/${id}/restore`, { method: "POST" }),
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["removed-files"] });
      // Restoring gives the episode its file back and ends its hold.
      qc.invalidateQueries({ queryKey: ["series"] });
      qc.invalidateQueries({ queryKey: ["episodes"] });
      qc.invalidateQueries({ queryKey: ["wanted"] });
    },
  });
}

interface RegrabResult {
  result: "grabbed" | "no_match" | "skipped";
  same_release: boolean;
  release_title?: string;
  reason?: string;
}

/**
 * Downloads a removed file again: the same release when it held this
 * episode alone and is still listed, otherwise a search for this episode
 * alone (never a season pack, which would replace the other episodes'
 * files).
 */
export function useGrabRemovedFileAgain() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      apiFetch<RegrabResult>(`/removed-files/${id}/grab`, { method: "POST" }),
    onSuccess: (r) => {
      if (r.result === "grabbed") {
        toast.success(
          r.same_release
            ? `Downloading the same release again: ${r.release_title}`
            : `Downloading ${r.release_title}`,
        );
      } else {
        toast.info(r.reason || "Nothing was downloaded");
      }
    },
    onError: (err) => toast.error((err as Error).message),
    // Asking for the episode ends its hold, whatever the search found.
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["series"] });
      qc.invalidateQueries({ queryKey: ["episodes"] });
      qc.invalidateQueries({ queryKey: ["wanted"] });
    },
  });
}
