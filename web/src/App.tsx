import { lazy, Suspense } from "react";
import { Route, Routes, useLocation } from "react-router-dom";
import { Providers } from "./app/providers";
import { AppRouter } from "./app/router";

const SharePage = lazy(() => import("@/features/share/SharePage").then((m) => ({ default: m.SharePage })));

export function App() {
  const { pathname } = useLocation();
  return (
    <Providers>
      {pathname.startsWith("/s/") ? (
        // Public share links: no sign-in and none of the app around them.
        <Suspense fallback={null}>
          <Routes>
            <Route path="/s/:token" element={<SharePage />} />
          </Routes>
        </Suspense>
      ) : (
        <AppRouter />
      )}
    </Providers>
  );
}
