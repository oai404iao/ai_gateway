import { render } from "@testing-library/react";
import type { ReactElement } from "react";
import { BrowserRouter } from "react-router";
import { AppProviders } from "@/app/providers";
import { AppRouter } from "@/app/router";

export function renderConsoleApp(path = "/") {
  return renderConsolePage(path, <AppRouter />);
}

export function renderConsolePage(path: string, page: ReactElement) {
  window.history.replaceState({}, "", path);
  return render(
    <AppProviders>
      <BrowserRouter>{page}</BrowserRouter>
    </AppProviders>,
  );
}
