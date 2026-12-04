import { copyFile, mkdir } from 'node:fs/promises';

await mkdir('assets/dist', { recursive: true });
await Promise.all([
  copyFile('assets/app.js', 'assets/dist/app.js'),
  copyFile('node_modules/htmx.org/dist/htmx.min.js', 'assets/dist/htmx.js'),
  copyFile('node_modules/@alpinejs/csp/dist/cdn.min.js', 'assets/dist/alpine.js'),
]);
