import { ipAddress, next, waitUntil } from "@vercel/functions";

export const config = { matcher: ["/", "/v1/:path*"] };

export default function middleware(request) {
  const { hostname, pathname } = new URL(request.url);
  const root = pathname === "/";
  const ip = ipAddress(request);
  const agent = request.headers.get("user-agent");
  if (["argus.eshayat.com", "api.argus.eshayat.com"].includes(hostname)
      && ip && agent && !["HEAD", "OPTIONS"].includes(request.method)
      && request.headers.get("dnt") !== "1" && request.headers.get("sec-gpc") !== "1") {
    // Never forward project names, credentials, request bodies or query strings.
    const path = root ? "/" : "/v1";
    waitUntil(fetch("https://plausible.eshayat.com/api/event", {
      method: "POST",
      headers: { "Content-Type": "application/json", "User-Agent": agent, "X-Forwarded-For": ip },
      body: JSON.stringify({ name: "pageview", domain: "argus.eshayat.com", url: `https://${hostname}${path}` }),
      signal: AbortSignal.timeout(2500),
    }).catch(() => {}));
  }
  return root ? new Response(null, { status: 307, headers: { Location: "/health" } }) : next();
}
