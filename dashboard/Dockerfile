FROM node:22-bookworm-slim AS build
WORKDIR /app
COPY package.json package-lock.json ./
# react-simple-maps declares React <=18 as a peer; the app runs on React 19.
RUN npm ci --legacy-peer-deps --no-audit --no-fund
COPY . .
# Rewrites are resolved at build time: where the dashboard finds the API.
ARG ANALYTICS_API_URL=http://analytics:8080
ENV ANALYTICS_API_URL=$ANALYTICS_API_URL NEXT_TELEMETRY_DISABLED=1
RUN npx next build

FROM node:22-bookworm-slim
WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1
COPY --from=build /app ./
USER node
EXPOSE 3000
CMD ["npx", "next", "start", "-p", "3000"]
