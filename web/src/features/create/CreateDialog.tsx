import { Dialog } from "../../ui/Dialog";
import { AddDatabase } from "../databases/AddDatabase";
import { ConnectProject, ConnectToDatabase } from "../databases/Connect";
import { MoveServices } from "../move/MoveServices";
import { NewEnvironment } from "./NewEnvironment";
import { NewOrg } from "./NewOrg";
import { NewProject } from "./NewProject";
import { NewService } from "./NewService";
import type { CreateRequest } from "./open";

/**
 * The create dialog for a request (open.tsx loads this lazily): new
 * organization, project, environment, service or database, and services to
 * another project, in the shared modal.
 */
export default function CreateDialog({
  request,
  onClose,
}: {
  request: CreateRequest;
  onClose: () => void;
}) {
  switch (request.kind) {
    case "org":
      return (
        <Dialog title="New organization" onClose={onClose}>
          <NewOrg onClose={onClose} />
        </Dialog>
      );
    case "project":
      return <NewProject onClose={onClose} />;
    case "environment":
      return (
        <Dialog
          title={`New environment in ${request.project}`}
          onClose={onClose}
        >
          <NewEnvironment
            project={request.project}
            cloneFrom={request.cloneFrom}
            onClose={onClose}
          />
        </Dialog>
      );
    case "database":
      return (
        <Dialog title="Add database" onClose={onClose}>
          <AddDatabase environment={request.environment} onClose={onClose} />
        </Dialog>
      );
    case "connect":
      return "to" in request ? (
        <ConnectProject to={request.to} onClose={onClose} />
      ) : (
        <ConnectToDatabase {...request} onClose={onClose} />
      );
    case "move":
      return <MoveServices {...request} onClose={onClose} />;
    case "service":
      return (
        <NewService
          env={request.env}
          source={request.source}
          template={request.template}
          onClose={onClose}
        />
      );
  }
}
