import { Suspense } from "react";
import { Outlet, Link } from "react-router";
import { Frame, FramePanel } from "@/components/ui/frame";
import { Spinner } from "@/components/ui/spinner";
import { LocaleToggle } from "@/components/shared/locale-toggle";
import { Brand } from "@/components/shared/brand";
import { useI18n } from "@/app/i18n";
import { useDelayedLoading } from "@/lib/loading-delay";

function AuthRouteFallback() {
  const { t } = useI18n();
  const showLoading = useDelayedLoading(true);
  return (
    <div
      role="status"
      aria-busy="true"
      aria-label={t("Loading")}
      className="flex min-h-[17rem] items-center justify-center"
    >
      <Spinner className={showLoading ? "size-6" : "invisible size-6"} />
    </div>
  );
}

export function AuthLayout() {
  return (
    <div className="flex min-h-svh flex-col bg-muted">
      <header className="flex items-center justify-between border-b bg-background px-5 py-4 sm:px-10">
        <Link to="/login" className="rounded-md">
          <Brand compact />
        </Link>
        <LocaleToggle />
      </header>
      <main className="flex flex-1 items-center justify-center px-4 pt-6 pb-14 sm:pb-24">
        <Frame className="w-full max-w-md">
          <FramePanel className="p-6 sm:p-8">
            <Suspense fallback={<AuthRouteFallback />}>
              <Outlet />
            </Suspense>
          </FramePanel>
        </Frame>
      </main>
    </div>
  );
}
