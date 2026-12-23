FROM node:26-slim

WORKDIR /app
COPY server.js .

ENV PORT=3000 \
    APP_VERSION=1.0.0 \
    NODE_ENV=production

EXPOSE 3000
USER node

CMD ["node", "server.js"]
