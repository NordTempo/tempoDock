import { Link } from "@tanstack/react-router";
import { useSeesPlatform } from "../../data/queries";

/**
 * What to show where `what` ("Traces", "App metrics") needs tracing and it
 * is off: a button to the console's Features for operators, who to ask for
 * everyone else.
 */
export function TracingOff({ what }: { what: string }) {
  const operator = useSeesPlatform();
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
      <p className="text-mut">
        {what} need tracing, which is off on this Dock. Once it is on, apps with
        an OpenTelemetry SDK send them from their next deploy.
        {!operator && " An operator can turn it on."}
      </p>
      {operator && (
        <Link to="/console/features" className="btn sm">
          Turn on tracing
        </Link>
      )}
    </div>
  );
}
