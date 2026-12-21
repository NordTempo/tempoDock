import {
  createFileRoute,
  Link,
  Outlet,
  useMatch,
  useNavigate,
} from "@tanstack/react-router";
import { useState } from "react";
import { useIsOperator } from "../data/queries";
import { matchTopics } from "../features/help/search";
import { HelpResults, TopicList, topicItem } from "../features/help/Topic";
import { type TopicId, topics } from "../features/help/topics";
import { useOrg } from "../shell/location";
import { Button, PageBar } from "../ui/kit";

// Help as pages (ADR 0076's Help): every topic in a column beside the
// open topic or guide page. The ? panel (features/help) is the usual way
// in; these give a topic or a guide page its own address.
export const Route = createFileRoute("/_app/$org/help")({
  component: HelpPages,
});

function HelpPages() {
  const org = useOrg();
  const navigate = useNavigate();
  const operator = useIsOperator();
  const inGuide = !!useMatch({
    from: "/_app/$org/help/guide/$page",
    shouldThrow: false,
  });
  const [query, setQuery] = useState("");
  const [browsing, setBrowsing] = useState(false);
  const matches = matchTopics(query, operator);
  const leave = () => {
    setQuery("");
    setBrowsing(false);
  };
  const show = (topic: TopicId) => {
    leave();
    navigate({ to: "/$org/help/$topic", params: { org, topic } });
  };
  return (
    <>
      <PageBar title="Help" />
      <div className="mx-auto flex w-full max-w-page flex-col md:flex-row">
        <div className="px-4 pt-3 md:sticky md:top-[calc(var(--shell-top)+64px)] md:max-h-[calc(100vh-var(--shell-top)-64px)] md:w-[220px] md:shrink-0 md:overflow-y-auto md:border-r md:border-line md:px-3 md:py-4">
          <div className="flex gap-2 md:mb-4">
            <input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={(e) => {
                const first = matches[0];
                if (e.key === "Enter" && first) show(first.id);
              }}
              placeholder="Search help"
              aria-label="Search help"
              className="field min-w-0 flex-1 py-1"
            />
            <Button
              className="md:hidden"
              aria-expanded={browsing}
              onClick={() => setBrowsing(!browsing)}
            >
              All topics
            </Button>
          </div>
          <div className={browsing ? "pt-3" : "max-md:hidden"}>
            <TopicList
              operator={operator}
              item={(id) => (
                <Link
                  to="/$org/help/$topic"
                  params={{ org, topic: id }}
                  className={topicItem}
                  activeProps={{ "aria-current": "true" }}
                  onClick={leave}
                >
                  {topics[id].title}
                </Link>
              )}
            />
            <Link
              to="/$org/help/guide/$page"
              params={{ org, page: "README" }}
              className={`${topicItem} mt-3`}
              aria-current={inGuide ? "true" : undefined}
              onClick={leave}
            >
              The full guide
            </Link>
          </div>
        </div>
        <div className="min-w-0 flex-1 px-4 pt-6 pb-10 sm:px-7">
          {query.trim() ? (
            <HelpResults query={query} matches={matches} onPick={show} />
          ) : (
            <Outlet />
          )}
        </div>
      </div>
    </>
  );
}
