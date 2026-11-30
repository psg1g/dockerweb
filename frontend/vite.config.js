import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// Фронтенд ходит на бэкенд напрямую (VITE_API_URL), поэтому на бэкенде нужен CORS.
// Порт 5173 должен входить в CORS_ORIGINS бэкенда.
export default defineConfig({
  plugins: [react()],
  server: { port: 5173, host: '127.0.0.1' },
});
