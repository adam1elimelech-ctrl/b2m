// B2ME edge: b2me.info and www.b2me.info on Cloudflare, in front of the Cloud Run server in Tel Aviv.
// Cloud Run cannot map a custom domain in me-west1, so this Worker forwards every request to the
// run.app address. It tells the server the visitor's real address (CF-Connecting-IP), the domain they
// asked for (X-Forwarded-Host), and proves it is our Worker with EDGE_KEY (a secret set in Cloudflare
// and in Cloud Run). Settings (Worker → Settings → Variables): ORIGIN (text), EDGE_KEY (secret).
export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.hostname === 'www.b2me.info') {
      return Response.redirect('https://b2me.info' + url.pathname + url.search, 301);
    }
    const origin = (env.ORIGIN || 'https://b2me-361718735786.me-west1.run.app').replace(/\/$/, '');
    const headers = new Headers(request.headers);
    headers.set('X-Forwarded-Host', url.hostname);
    headers.set('X-Forwarded-Proto', 'https');
    headers.set('X-B2ME-Edge', env.EDGE_KEY || '');
    const init = { method: request.method, headers, redirect: 'manual' };
    if (request.method !== 'GET' && request.method !== 'HEAD') init.body = request.body;
    const upstream = await fetch(origin + url.pathname + url.search, init);
    const response = new Response(upstream.body, upstream);
    const loc = response.headers.get('Location');
    if (loc && loc.startsWith(origin)) response.headers.set('Location', 'https://' + url.hostname + loc.slice(origin.length));
    return response;
  },
};
