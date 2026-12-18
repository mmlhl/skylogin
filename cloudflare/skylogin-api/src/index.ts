/**
 * skylogin-api — SkyLogin 版本检查 + 正版溯源查询 + 更新公告接口
 *
 * 客户端接口（公开）：
 *   GET /version/check?build=N[&version=V][&since_build=M] → 最新版本信息、更新判断与多版本更新日志
 *   GET /version/verify?sha256=<hex>   → 按安装包 SHA-256 查询官方登记记录与 Attestation 地址
 *   GET /version/verify?build=N        → 按构建号查询官方登记记录与 Attestation 地址
 *   GET /announcements?version=N       → 增量拉取公告
 *
 * 管理接口（需请求头 X-App-Key，密钥用 `wrangler secret put APP_KEY` 设置）：
 *   POST /admin/version                → 发布/更新版本（按 build upsert）
 *   POST /admin/announcement           → 发布公告
 *   POST /admin/announcement/delete    → 删除公告
 */

export interface Env {
  DB: D1Database;
  APP_KEY?: string;
}

interface VersionRow {
  version: string;
  build: number;
  download_url: string;
  direct_url: string;
  sha256: string;
  size: number;
  attestation_url: string;
  commit_sha: string;
  run_url: string;
  changelog: string;
  force: number;
  created_at: string;
}

function json(data: unknown, headers: Record<string, string> = {}, status = 200): Response {
  return new Response(JSON.stringify(data), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });
}

function err(message: string, status = 400): Response {
  return json({ error: message }, {}, status);
}

function parseContent(raw: unknown): Record<string, unknown> {
  try {
    const v = typeof raw === "string" ? JSON.parse(raw) : raw;
    return v && typeof v === "object" ? (v as Record<string, unknown>) : {};
  } catch {
    return {};
  }
}

interface VersionChangelogRow {
  version: string;
  build: number;
  changelog: string;
  created_at: string;
}

interface VersionChangelogItem {
  version: string;
  build: number;
  changelog: string;
  published_at: string;
}

function parseSemver(raw: string): [number, number, number] | null {
  const s = raw.trim().replace(/^v/i, "").split(/[+-]/)[0];
  const m = /^(\d+)\.(\d+)(?:\.(\d+))?$/.exec(s);
  if (!m) return null;
  return [Number(m[1]), Number(m[2]), Number(m[3] ?? "0")];
}

function compareSemver(a: string, b: string): number | null {
  const pa = parseSemver(a);
  const pb = parseSemver(b);
  if (!pa || !pb) return null;
  for (let i = 0; i < 3; i++) {
    if (pa[i] !== pb[i]) return pa[i] > pb[i] ? 1 : -1;
  }
  return 0;
}

function dedupeChangelogs(rows: VersionChangelogRow[]): VersionChangelogItem[] {
  const seen = new Set<string>();
  const list: VersionChangelogItem[] = [];
  for (const row of rows) {
    const text = (row.changelog ?? "").trim();
    if (!text) continue;
    const parsed = parseSemver(row.version);
    const key = parsed ? parsed.join(".") : row.version.trim().replace(/^v/i, "").toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    list.push({
      version: row.version,
      build: row.build,
      changelog: row.changelog,
      published_at: row.created_at,
    });
  }
  return list;
}

function formatVersion(row: VersionRow, clientBuild: number | null, hasUpdateOverride?: boolean) {
  return {
    version: row.version,
    build: row.build,
    download_url: row.download_url,
    direct_url: row.direct_url ?? "",
    sha256: row.sha256 ?? "",
    size: Number(row.size ?? 0),
    attestation_url: row.attestation_url ?? "",
    commit_sha: row.commit_sha ?? "",
    run_url: row.run_url ?? "",
    changelog: row.changelog ?? "",
    force:
      hasUpdateOverride !== undefined
        ? hasUpdateOverride && row.force === 1
        : clientBuild === null
          ? row.force === 1
          : row.force === 1 && row.build > clientBuild,
    published_at: row.created_at,
  };
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    const url = new URL(request.url);
    const CORS = {
      "Access-Control-Allow-Origin": "*",
      "Access-Control-Allow-Headers": "content-type, x-app-key",
      "Access-Control-Allow-Methods": "GET, POST, OPTIONS",
    };
    if (request.method === "OPTIONS") return new Response(null, { status: 204, headers: CORS });

    try {
      if (url.pathname === "/version/check" && request.method === "GET") {
        const latest = await env.DB.prepare(
          `SELECT version, build, download_url, direct_url, sha256, size, attestation_url, commit_sha, run_url, changelog, force, created_at
           FROM versions ORDER BY build DESC LIMIT 1`
        ).first<VersionRow>();

        if (!latest) return json({ has_update: false, latest: null, changelogs: [] }, CORS);

        const rawBuild = Number(url.searchParams.get("build") ?? "0");
        const clientBuild = Number.isFinite(rawBuild) ? Math.trunc(rawBuild) : 0;
        const clientVersion = (url.searchParams.get("version") ?? "").trim();
        const rawSince = Number(url.searchParams.get("since_build") ?? "0");
        const sinceBuild = Number.isFinite(rawSince) && rawSince > 0 ? Math.trunc(rawSince) : 0;

        const cmp = clientVersion ? compareSemver(latest.version, clientVersion) : null;
        let hasUpdate: boolean;
        if (clientBuild <= 0) {
          hasUpdate = cmp !== null ? cmp > 0 : latest.build > 0;
        } else if (cmp !== null) {
          hasUpdate = cmp > 0 ? true : cmp < 0 ? false : latest.build > clientBuild;
        } else {
          hasUpdate = latest.build > clientBuild;
        }

        let changelogs: VersionChangelogItem[] = [];
        if (hasUpdate) {
          const effectiveSince = sinceBuild > 0 ? sinceBuild : clientBuild;
          let rows: VersionChangelogRow[];
          if (effectiveSince > 0) {
            const q = await env.DB.prepare(
              `SELECT version, build, changelog, created_at
               FROM versions WHERE build > ?1 ORDER BY build DESC LIMIT 30`
            )
              .bind(effectiveSince)
              .all<VersionChangelogRow>();
            rows = q.results ?? [];
          } else {
            const q = await env.DB.prepare(
              `SELECT version, build, changelog, created_at
               FROM versions ORDER BY build DESC LIMIT 30`
            ).all<VersionChangelogRow>();
            rows = q.results ?? [];
          }
          if (clientVersion && parseSemver(clientVersion) !== null) {
            rows = rows.filter((r) => {
              const c = compareSemver(r.version, clientVersion);
              return c === null ? r.build > effectiveSince : c > 0;
            });
          }
          changelogs = dedupeChangelogs(rows);
          if (changelogs.length === 0 && (latest.changelog ?? "").trim() !== "") {
            changelogs = [
              {
                version: latest.version,
                build: latest.build,
                changelog: latest.changelog,
                published_at: latest.created_at,
              },
            ];
          }
        }

        return json(
          {
            has_update: hasUpdate,
            latest: formatVersion(latest, clientBuild, hasUpdate),
            changelogs,
          },
          { ...CORS, "Cache-Control": "public, max-age=300" }
        );
      }

      if (url.pathname === "/version/verify" && request.method === "GET") {
        const sha = (url.searchParams.get("sha256") ?? "").trim().toLowerCase();
        const buildParam = (url.searchParams.get("build") ?? "").trim();
        let row: VersionRow | null = null;
        if (sha) {
          if (!/^[0-9a-f]{64}$/.test(sha)) return err("invalid sha256");
          row = await env.DB.prepare(
            `SELECT version, build, download_url, direct_url, sha256, size, attestation_url, commit_sha, run_url, changelog, force, created_at
             FROM versions WHERE lower(sha256) = ?1 ORDER BY build DESC LIMIT 1`
          )
            .bind(sha)
            .first<VersionRow>();
        } else if (buildParam) {
          const b = Number(buildParam);
          if (!Number.isInteger(b) || b <= 0) return err("invalid build");
          row = await env.DB.prepare(
            `SELECT version, build, download_url, direct_url, sha256, size, attestation_url, commit_sha, run_url, changelog, force, created_at
             FROM versions WHERE build = ?1 ORDER BY id DESC LIMIT 1`
          )
            .bind(b)
            .first<VersionRow>();
        } else {
          return err("sha256 or build required");
        }
        if (!row) {
          return json({ found: false, record: null }, { ...CORS, "Cache-Control": "no-store" });
        }
        return json(
          { found: true, record: formatVersion(row, null) },
          { ...CORS, "Cache-Control": "public, max-age=300" }
        );
      }

      if (url.pathname === "/announcements" && request.method === "GET") {
        const since = Number(url.searchParams.get("version") ?? "0") || 0;
        const { results } = await env.DB.prepare(
          `SELECT id, type, title, content, version, build_code, created_at
           FROM announcements WHERE version > ?1 ORDER BY version ASC LIMIT 50`
        )
          .bind(since)
          .all();
        const rows = (results ?? []).map((r) => ({
          ...(r as Record<string, unknown>),
          content: parseContent((r as { content: unknown }).content),
        }));
        return json(rows, { ...CORS, "Cache-Control": "public, max-age=300" });
      }

      if (url.pathname.startsWith("/admin/")) {
        if (!env.APP_KEY) return err("admin disabled: set APP_KEY secret first", 503);
        if (request.headers.get("X-App-Key") !== env.APP_KEY) return err("unauthorized", 401);

        if (url.pathname === "/admin/version" && request.method === "POST") {
          const body = (await request.json()) as Record<string, unknown>;
          const version = String(body.version ?? "").trim();
          const build = Number(body.build);
          const downloadUrl = String(body.download_url ?? "").trim();
          const directUrl = String(body.direct_url ?? "").trim();
          const sha256 = String(body.sha256 ?? "").trim().toLowerCase();
          const size = Math.max(0, Math.trunc(Number(body.size ?? 0) || 0));
          const attestationUrl = String(body.attestation_url ?? "").trim();
          const commitSha = String(body.commit_sha ?? "").trim();
          const runUrl = String(body.run_url ?? "").trim();
          if (!version) return err("version required");
          if (!Number.isInteger(build) || build <= 0) return err("build must be positive int");
          if (!downloadUrl) return err("download_url required");
          if (sha256 && !/^[0-9a-f]{64}$/.test(sha256)) return err("invalid sha256");

          await env.DB.prepare(
            `INSERT INTO versions (version, build, download_url, direct_url, sha256, size, attestation_url, commit_sha, run_url, changelog, force)
             VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11)
             ON CONFLICT (build) DO UPDATE SET
               version = excluded.version,
               download_url = excluded.download_url,
               direct_url = excluded.direct_url,
               sha256 = excluded.sha256,
               size = excluded.size,
               attestation_url = excluded.attestation_url,
               commit_sha = excluded.commit_sha,
               run_url = excluded.run_url,
               changelog = excluded.changelog,
               force = excluded.force`
          )
            .bind(
              version,
              build,
              downloadUrl,
              directUrl,
              sha256,
              size,
              attestationUrl,
              commitSha,
              runUrl,
              String(body.changelog ?? ""),
              body.force === true ? 1 : 0
            )
            .run();
          return json({ ok: true });
        }

        if (url.pathname === "/admin/announcement" && request.method === "POST") {
          const body = (await request.json()) as Record<string, unknown>;
          const type = String(body.type ?? "");
          const title = String(body.title ?? "").trim();
          const version = Number(body.version);
          if (type !== "update" && type !== "notification") return err("type must be update or notification");
          if (!title) return err("title required");
          if (!Number.isInteger(version) || version <= 0) return err("version must be positive int");
          const build =
            body.build_code === null || body.build_code === undefined || body.build_code === ""
              ? null
              : Number(body.build_code);
          await env.DB.prepare(
            `INSERT INTO announcements (type, title, content, version, build_code)
             VALUES (?1, ?2, ?3, ?4, ?5)`
          )
            .bind(type, title, JSON.stringify(body.content ?? {}), version, build)
            .run();
          return json({ ok: true });
        }

        if (url.pathname === "/admin/announcement/delete" && request.method === "POST") {
          const body = (await request.json()) as Record<string, unknown>;
          const id = Number(body.id);
          if (!Number.isInteger(id)) return err("id required");
          await env.DB.prepare(`DELETE FROM announcements WHERE id = ?1`).bind(id).run();
          return json({ ok: true });
        }

        return err("not found", 404);
      }

      return err("not found", 404);
    } catch (e) {
      return err(e instanceof Error ? e.message : "internal error", 500);
    }
  },
};
