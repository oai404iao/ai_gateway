import { Component, type ReactNode } from "react";
import { AlertCircle } from "lucide-react";
import { translate } from "@/app/i18n";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";

interface Props {
  children: ReactNode;
  resetKey?: string;
}
interface State {
  error: Error | null;
  prevResetKey?: string;
}

/** Catches render-time errors so a single broken page does not blank the SPA. */
export class ErrorBoundary extends Component<Props, State> {
  state: State = { error: null, prevResetKey: this.props.resetKey };

  static getDerivedStateFromError(error: Error): Partial<State> {
    return { error };
  }

  static getDerivedStateFromProps(props: Props, state: State): Partial<State> | null {
    if (props.resetKey !== state.prevResetKey) {
      return { error: null, prevResetKey: props.resetKey };
    }
    return null;
  }

  componentDidCatch(error: Error, info: { componentStack: string | null }) {
    console.error("Unhandled render error", error, info);
  }

  reset = () => this.setState({ error: null });

  render() {
    if (this.state.error) {
      return (
        <div className="flex flex-col gap-4 p-6">
          <Alert variant="destructive">
            <AlertCircle data-icon="inline-start" />
            <AlertTitle>{translate("Something went wrong")}</AlertTitle>
            <AlertDescription>{this.state.error.message}</AlertDescription>
          </Alert>
          <Button variant="outline" className="self-start" onClick={this.reset}>
            {translate("Try again")}
          </Button>
        </div>
      );
    }
    return this.props.children;
  }
}
