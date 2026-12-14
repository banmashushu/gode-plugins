/**
 * Gode Atlassian Cloud OAuth 2.0 (3LO) Stateless Token Exchange Proxy
 *
 * Security design:
 *  - Holds ONLY ATLASSIAN_CLIENT_ID and ATLASSIAN_CLIENT_SECRET in Cloudflare Secrets.
 *  - Stores ZERO user tokens, ZERO cookies, ZERO logs of authorization codes or tokens.
 *  - Enforces strict loopback redirect_uri validation (http://127.0.0.1:<port>/callback)
 *    so authorization codes can never be redeemed by an external web origin.
 *  - Returns Cache-Control: no-store on all token responses.
 */

const ATLASSIAN_AUTHORIZE_URL = "https://auth.atlassian.com/authorize";
const ATLASSIAN_TOKEN_URL = "https://auth.atlassian.com/oauth/token";
const DEFAULT_SCOPES = [
  "offline_access",
  "read:jira-user",
  "read:jira-work",
  "write:jira-work",
  "read:confluence-content.all",
  "read:confluence-space.summary",
  "search:confluence",
  "read:page:confluence",
  "read:space:confluence",
  "read:attachment:confluence",
].join(" ");

const LOOPBACK_CALLBACK_RE = /^http:\/\/127\.0\.0\.1:(\d{2,5})\/callback$/;

function jsonResponse(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      "Cache-Control": "no-store",
      "X-Content-Type-Options": "nosniff",
    },
  });
}

function isAllowedRedirectURI(raw, allowedPortsCSV) {
  if (typeof raw !== "string") return false;
  const m = LOOPBACK_CALLBACK_RE.exec(raw.trim());
  if (!m) return false;
  const port = Number(m[1]);
  if (!Number.isInteger(port) || port < 1024 || port > 65535) return false;
  if (allowedPortsCSV && allowedPortsCSV.trim() !== "") {
    const allowed = new Set(
      allowedPortsCSV
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean)
    );
    return allowed.has(String(port));
  }
  return true;
}

async function forwardToAtlassian(payload) {
  const resp = await fetch(ATLASSIAN_TOKEN_URL, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
    },
    body: JSON.stringify(payload),
  });
  const text = await resp.text();
  return new Response(text, {
    status: resp.status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      "Cache-Control": "no-store",
      "X-Content-Type-Options": "nosniff",
    },
  });
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    const path = url.pathname.replace(/\/+$/, "") || "/";

    if (request.method === "GET" && path === "/health") {
      return jsonResponse({ ok: true, service: "gode-atlassian-oauth" });
    }

    if (request.method === "GET" && path === "/config") {
      if (!env.ATLASSIAN_CLIENT_ID) {
        return jsonResponse({ error: "not_configured", error_description: "ATLASSIAN_CLIENT_ID is not set" }, 503);
      }
      return jsonResponse({
        clientId: env.ATLASSIAN_CLIENT_ID,
        authorizeUrl: ATLASSIAN_AUTHORIZE_URL,
        scopes: env.ATLASSIAN_SCOPES || DEFAULT_SCOPES,
      });
    }

    if (request.method === "POST" && path === "/token/exchange") {
      if (!env.ATLASSIAN_CLIENT_ID || !env.ATLASSIAN_CLIENT_SECRET) {
        return jsonResponse({ error: "not_configured", error_description: "OAuth credentials not configured" }, 503);
      }
      let body;
      try {
        body = await request.json();
      } catch {
        return jsonResponse({ error: "invalid_request", error_description: "Invalid JSON body" }, 400);
      }
      const code = typeof body?.code === "string" ? body.code.trim() : "";
      const redirectURI = typeof body?.redirect_uri === "string" ? body.redirect_uri.trim() : "";
      if (!code) {
        return jsonResponse({ error: "invalid_request", error_description: "Missing code" }, 400);
      }
      if (!isAllowedRedirectURI(redirectURI, env.ALLOWED_CALLBACK_PORTS)) {
        return jsonResponse(
          { error: "invalid_redirect_uri", error_description: "redirect_uri must be http://127.0.0.1:<port>/callback" },
          400
        );
      }
      return forwardToAtlassian({
        grant_type: "authorization_code",
        client_id: env.ATLASSIAN_CLIENT_ID,
        client_secret: env.ATLASSIAN_CLIENT_SECRET,
        code,
        redirect_uri: redirectURI,
      });
    }

    if (request.method === "POST" && path === "/token/refresh") {
      if (!env.ATLASSIAN_CLIENT_ID || !env.ATLASSIAN_CLIENT_SECRET) {
        return jsonResponse({ error: "not_configured", error_description: "OAuth credentials not configured" }, 503);
      }
      let body;
      try {
        body = await request.json();
      } catch {
        return jsonResponse({ error: "invalid_request", error_description: "Invalid JSON body" }, 400);
      }
      const refreshToken = typeof body?.refresh_token === "string" ? body.refresh_token.trim() : "";
      if (!refreshToken) {
        return jsonResponse({ error: "invalid_request", error_description: "Missing refresh_token" }, 400);
      }
      return forwardToAtlassian({
        grant_type: "refresh_token",
        client_id: env.ATLASSIAN_CLIENT_ID,
        client_secret: env.ATLASSIAN_CLIENT_SECRET,
        refresh_token: refreshToken,
      });
    }

    return jsonResponse({ error: "not_found" }, 404);
  },
};
