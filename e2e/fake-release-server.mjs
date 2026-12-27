// A stand-in for the GitHub Releases API, for incoming-release-notes-3940
// (ut-docs#3940; run-till-incoming-notes.sh starts it and points the till at
// it with UT_UPDATE_RELEASES_URL). No dependencies — plain node:http.
//
//   GET  /latest              releases/latest: tag OFFERED + a release-notes.json
//                             asset on this server ("ok") or a 404 path ("broken")
//   GET  /release-notes.json  the bundle file
//   POST /_mode?m=ok|broken   switch the asset the next /latest advertises
//   POST /_mode?m=current|down the running version is the newest | 503
//                             (power-panel-update-8701)
//   POST /_mode?m=nofile      the new version is out without this till's file (ut-docs#8981)
//   GET  /_info               {"running","versions"} for the spec's assertions
//
// Usage: node fake-release-server.mjs <port> <bundle.json> <running> <offered> <skipped> [dead port]
// A dead port takes connections and never answers.
import http from 'node:http';
import fs from 'node:fs';
import net from 'node:net';

const [port, bundlePath, running, offered, skipped, deadPort] = process.argv.slice(2);
if (!port || !bundlePath || !running || !offered || !skipped) {
  console.error('usage: fake-release-server.mjs <port> <bundle> <running> <offered> <skipped>');
  process.exit(2);
}
const base = `http://127.0.0.1:${port}`;
// The power till (dead port) is offered nothing until a test asks: it would
// start to fetch the version by itself minutes before its first test.
let mode = deadPort ? 'current' : 'ok';
if (deadPort) net.createServer((c) => c.on('error', () => {})).listen(Number(deadPort), '127.0.0.1');

const json = (res, code, body) => {
  res.writeHead(code, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify(body));
};

http
  .createServer((req, res) => {
    const url = new URL(req.url, base);
    if (req.method === 'GET' && url.pathname === '/latest') {
      if (mode === 'down') return json(res, 503, { error: 'down' });
      const tag = mode === 'current' ? running : offered;
      // The archives the till looks for before it offers a version.
      const files = mode === 'nofile' ? [] : ['linux_amd64', 'linux_arm64', 'darwin_amd64', 'darwin_arm64'].map((s) => `unitill-pos_${tag}_${s}.tar.gz`);
      const asset = mode === 'ok' ? '/release-notes.json' : '/missing/release-notes.json';
      return json(res, 200, {
        tag_name: `v${tag}`,
        html_url: `https://github.com/universaltill/universal-till/releases/tag/v${tag}`,
        assets: [
          { name: 'release-notes.json', state: 'uploaded', browser_download_url: base + asset },
          ...files.map((name) => ({ name, state: 'uploaded', browser_download_url: `${base}/missing/${name}` })),
        ],
      });
    }
    if (req.method === 'GET' && url.pathname === '/release-notes.json') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      return res.end(fs.readFileSync(bundlePath));
    }
    if (req.method === 'POST' && url.pathname === '/_mode') {
      const m = url.searchParams.get('m');
      if (!['ok', 'broken', 'current', 'down', 'nofile'].includes(m)) return json(res, 400, { error: 'unknown mode' });
      mode = m;
      return json(res, 200, { mode });
    }
    if (req.method === 'GET' && url.pathname === '/_info') {
      return json(res, 200, { running: `v${running}`, versions: [`v${offered}`, `v${skipped}`] });
    }
    res.writeHead(404);
    res.end();
  })
  .listen(Number(port), '127.0.0.1', () => console.log(`fake release server on ${base} (offering v${offered})`));
