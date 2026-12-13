// The browser only ever talks to this Next.js server. Requests to /api/v1/*
// are proxied to the Go backend, so the session cookie is first-party and no
// CORS configuration is needed.
//
// NOTE: rewrites are resolved at build time. BACKEND_INTERNAL_URL must be set
// when running `next build` (the Dockerfile does this via a build argument).
const backendUrl = (process.env.BACKEND_INTERNAL_URL || 'http://localhost:8080').replace(/\/$/, '');

/** @type {import('next').NextConfig} */
const nextConfig = {
  output: 'standalone',
  reactStrictMode: true,
  poweredByHeader: false,
  async rewrites() {
    return [{ source: '/api/v1/:path*', destination: `${backendUrl}/api/v1/:path*` }];
  },
  async headers() {
    return [
      {
        source: '/:path*',
        headers: [
          { key: 'X-Content-Type-Options', value: 'nosniff' },
          { key: 'X-Frame-Options', value: 'DENY' },
          { key: 'Referrer-Policy', value: 'same-origin' },
        ],
      },
    ];
  },
};

export default nextConfig;
