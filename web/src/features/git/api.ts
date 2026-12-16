import { useQuery } from "@tanstack/react-query";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";
import { keys } from "../../data/queries";
import type { ServiceRef } from "../../data/types";

// A service's GitHub source (ADR 0018), shared by Settings' Source section

type Schemas = components["schemas"];
export type GitConnection = Schemas["GitConnection"];
export type Commit = Schemas["Commit"];
export type GitSkip = Schemas["GitSkip"];

export const gitPath =
  "/api/v1/projects/{project}/environments/{environment}/services/{service}/git";

/**
 * The connection, if any; release events refetch it while it is shown
 * and enabled.
 */
export const useGitSource = (ref: ServiceRef, enabled = true) =>
  useQuery({
    queryKey: keys.git(ref),
    queryFn: () => body(api.GET(gitPath, { params: { path: ref } })),
    enabled,
  });

/**
 * The repositories the org can connect through Dock's GitHub App (ADR
 * 0031), for the connect form; fetched when the form opens.
 */
export const useGitHubRepos = (enabled: boolean) =>
  useQuery({
    queryKey: ["github", "repos"],
    queryFn: () => body(api.GET("/api/v1/github/repos")),
    enabled,
    staleTime: 60_000,
  });

/**
 * Queues a commit as if pushed: `ref` (a SHA, branch or tag), or the
 * connected branch's head when empty.
 */
export const useGitDeploy = (ref: ServiceRef) =>
  useAction(
    (gitRef: string) =>
      body(
        api.POST(`${gitPath}/deploy`, {
          params: { path: ref },
          body: gitRef ? { ref: gitRef } : {},
        }),
      ),
    () => [keys.git(ref), ["audit"]],
  );

export type GitProvider = Schemas["GitConnection"]["provider"];

/** What each provider is called, for copy. */
export const providerName: Record<GitProvider, string> = {
  github: "GitHub",
  gitlab: "GitLab",
  gitea: "Gitea or Forgejo",
};

const knownHosts: Record<string, GitProvider> = {
  "github.com": "github",
  "gitlab.com": "gitlab",
  "codeberg.org": "gitea",
  "gitea.com": "gitea",
};

/**
 * A typed repository address read the way the server reads it: its host,
 * its path, and the provider when Dock knows the host. Null for
 * owner/name.
 */
export function repoAddress(
  typed: string,
): { host: string; path: string; provider?: GitProvider } | null {
  if (!typed.includes("://")) return null;
  try {
    const u = new URL(typed.trim());
    return {
      host: u.host,
      path: u.pathname.replace(/^\/+|\/+$/g, "").replace(/\.git$/, ""),
      provider: knownHosts[u.host.toLowerCase()],
    };
  } catch {
    return null;
  }
}

/** The repository with its host, unless it is on GitHub: "gitlab.com/acme/shop". */
export const repoText = (c: GitConnection) =>
  c.provider === "github"
    ? c.repo
    : `${c.host.replace(/^https?:\/\//, "")}/${c.repo}`;

/** The repository's page on its host. */
export const repoURL = (c: GitConnection) => `${c.host}/${c.repo}`;

/** The branch's (and directory's) files on the repository's host. */
export function treeURL(c: GitConnection) {
  const at = `${c.branch}${c.dir ? `/${c.dir}` : ""}`;
  if (c.provider === "gitlab") return `${repoURL(c)}/-/tree/${at}`;
  if (c.provider === "gitea") return `${repoURL(c)}/src/branch/${at}`;
  return `${repoURL(c)}/tree/${at}`;
}

/** "acme/shop@main in apps/web/". */
export const targetText = (c: GitConnection) =>
  `${repoText(c)}@${c.branch}${c.dir ? ` in ${c.dir}/` : ""}`;

export const shortSha = (sha: string) => sha.slice(0, 7);

/** "abc1234 fix checkout (ada)", as `dock git` prints a commit. */
export const commitText = (c: Commit) =>
  `${shortSha(c.sha)}${c.message ? ` ${c.message}` : ""}${c.author ? ` (${c.author})` : ""}`;

/** The `dock git deploy` line for a ref. */
export const gitDeployCli = (ref: ServiceRef, gitRef: string) =>
  `dock git deploy${gitRef ? ` --ref ${gitRef}` : ""} -s ${ref.service} -e ${ref.environment}`;

const repoParams = (repo: string) => {
  const [owner = "", name = ""] = repo.split("/");
  return { owner, name };
};

/** A repository's branches, the default first; fetched while shown. */
export const useGitHubBranches = (repo: string, enabled = true) =>
  useQuery({
    queryKey: ["github", "branches", repo],
    queryFn: () =>
      body(
        api.GET("/api/v1/github/repos/{owner}/{name}/branches", {
          params: { path: repoParams(repo) },
        }),
      ),
    enabled: enabled && repo.includes("/"),
    staleTime: 60_000,
  });

/** A repository's directories at a branch, app-like ones first. */
export const useGitHubPaths = (repo: string, branch: string, enabled = true) =>
  useQuery({
    queryKey: ["github", "paths", repo, branch],
    queryFn: () =>
      body(
        api.GET("/api/v1/github/repos/{owner}/{name}/paths", {
          params: { path: repoParams(repo), query: { branch } },
        }),
      ),
    enabled: enabled && repo.includes("/") && !!branch,
    staleTime: 60_000,
  });
