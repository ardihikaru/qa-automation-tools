import React from 'react';
import ReactDOM from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';
import App from './App';
import { AuthProvider } from './auth/AuthContext';
import { ToastProvider } from './components/Toast';
import './index.css';
import { AiStatusProvider } from './lib/ai';

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <BrowserRouter>
      <AuthProvider>
        <AiStatusProvider>
          <ToastProvider>
            <App />
          </ToastProvider>
        </AiStatusProvider>
      </AuthProvider>
    </BrowserRouter>
  </React.StrictMode>
);
