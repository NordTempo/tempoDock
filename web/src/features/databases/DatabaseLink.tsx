import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import type { ConnectedDatabase } from "../../data/types";
import { useOrg } from "../../shell/location";
import { databasesQuery } from "./data";

/**
 * A link to the page of a shared database that a project is connected to;
 * plain text for someone who may see the project and not the database.
 */
export function DatabaseLink({
  database: { database, environment },
  title,
  className,
  children,
}: {
  database: ConnectedDatabase;
  title: string;
  className: string;
  children: ReactNode;
}) {
  const org = useOrg();
  const opens = useQuery(databasesQuery).data?.some(
    (d) => d.shared && d.project === database && d.environment === environment,
  );
  if (!opens)
    return (
      <span title={title} className={className}>
        {children}
      </span>
    );
  return (
    <Link
      to="/$org/$project/$environment/$service"
      params={{ org, project: database, environment, service: database }}
      title={title}
      className={`${className} hover:underline`}
    >
      {children}
    </Link>
  );
}
