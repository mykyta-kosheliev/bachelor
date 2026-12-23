'use strict';

const http = require('http');

const PORT = Number.parseInt(process.env.PORT || '3000', 10);
const APP_VERSION = process.env.APP_VERSION || '1.0.0';

const ITEMS = Object.freeze([
  { id: 1, name: 'Keyboard', price: 49.9 },
  { id: 2, name: 'Mouse', price: 19.9 },
  { id: 3, name: 'Monitor', price: 189.0 },
  { id: 4, name: 'Headset', price: 79.5 },
  { id: 5, name: 'Webcam', price: 59.0 },
]);

function send(response, status, body) {
  const payload = JSON.stringify(body);

  response.writeHead(status, {
    'Content-Type': 'application/json',
    'Content-Length': Buffer.byteLength(payload),
    'X-App-Version': APP_VERSION,
  });
  response.end(payload);
}

const server = http.createServer((request, response) => {
  const path = (request.url || '/').split('?')[0];

  if (request.method === 'GET' && path === '/ping') {
    return send(response, 200, { status: 'ok', version: APP_VERSION });
  }

  if (request.method === 'GET' && path === '/items') {
    return send(response, 200, ITEMS);
  }

  if (request.method === 'POST' && path === '/crash') {
    response.on('finish', () => process.exit(1));
    send(response, 200, { status: 'crashing' });

    return;
  }

  return send(response, 404, { error: 'not found' });
});

server.listen(PORT, () => {
  console.log(`version ${APP_VERSION} listening on port ${PORT}`);
});

function shutdown(signal) {
  console.log(`${signal}, shutting down`);

  server.close(() => process.exit(0));
  server.closeAllConnections();

  setTimeout(() => process.exit(0), 2000).unref();
}

process.on('SIGTERM', () => shutdown('SIGTERM'));
process.on('SIGINT', () => shutdown('SIGINT'));
