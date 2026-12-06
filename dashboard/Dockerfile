# Build stage
FROM node:20-alpine AS builder

WORKDIR /app

# Copy package files
COPY package*.json ./

# Install dependencies
RUN npm ci

# Copy source
COPY . .

# Build identity, shown in the sidebar (deploy.sh passes these; .git is not in the build context).
ARG GIT_SHA=""
ARG BUILD_TIME=""
ENV VITE_GIT_SHA=${GIT_SHA} VITE_BUILD_TIME=${BUILD_TIME}

# Build the app
RUN npm run build

# Production stage
FROM nginx:alpine

# Copy built files from builder
COPY --from=builder /app/dist /usr/share/nginx/html

# Copy nginx config. nginx.conf is gitignored (local); fresh clones build with
# --build-arg NGINX_CONF=nginx.conf.example and mount the real config at runtime
# (see deploy/qa-tool/docker-compose.prod.yml).
ARG NGINX_CONF=nginx.conf
COPY ${NGINX_CONF} /etc/nginx/conf.d/default.conf

# Expose port
EXPOSE 80

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget --no-verbose --tries=1 --spider http://localhost/health || exit 1

# Start nginx
CMD ["nginx", "-g", "daemon off;"]