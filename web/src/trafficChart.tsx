import { useId } from "react";
import { Accordion } from "../yads/components/Accordion";
import { focusRing } from "../yads/lib/focus";
import { Text } from "./ui";
import { formatBytes, formatCount, type TrafficBucket } from "./traffic";

const axisDate = new Intl.DateTimeFormat(undefined, {
  hour: "numeric",
  minute: "2-digit",
});
const axisDay = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
});
const fullDate = new Intl.DateTimeFormat(undefined, {
  dateStyle: "medium",
  timeStyle: "short",
});
const viewWidth = 760;
const viewHeight = 256;
const plot = { left: 66, top: 14, width: 672, height: 202 };

export function TrafficChart({
  buckets,
  label,
}: {
  buckets: TrafficBucket[];
  label: string;
}) {
  const titleId = useId();
  const textId = useId();
  if (!buckets.length)
    return (
      <Text className="traffic-placeholder" color="subtle">
        No intervals to display.
      </Text>
    );
  const base = plot.top + plot.height;
  const step = plot.width / buckets.length;
  const width = Math.max(1, Math.min(25, step * 0.72));
  const rawMax = Math.max(
    1,
    ...buckets.map((b) =>
      Math.max(b.requests, b.clientErrors + b.serverErrors),
    ),
  );
  const top = Math.ceil(rawMax / 2) * 2;
  const xp = (n: number) => plot.left + step * (n + 0.5);
  const yp = (n: number) => base - (n / top) * plot.height;
  const formatAxis =
    Date.parse(buckets.at(-1)?.start ?? "") -
      Date.parse(buckets[0]?.start ?? "") >=
    86_400_000
      ? axisDay
      : axisDate;
  const ticks = [
    ...new Set([0, Math.floor(buckets.length / 2), buckets.length - 1]),
  ];
  const line = buckets
    .map((b, i) => xp(i) + "," + yp(b.clientErrors + b.serverErrors))
    .join(" ");
  return (
    <figure className="traffic-chart">
      <svg
        viewBox={`0 0 ${viewWidth} ${viewHeight}`}
        role="img"
        aria-labelledby={titleId}
        aria-describedby={textId}
      >
        <title id={titleId}>Cloudflare edge traffic for {label}</title>
        <desc id={textId}>
          Bars show requests. The line shows HTTP errors. Expand Interval data
          for exact counts and bytes.
        </desc>
        {[top, top / 2, 0].map((n) => (
          <g key={n} className="traffic-gridline">
            <path d={`M${plot.left} ${yp(n)} H${plot.left + plot.width}`} />
            <text x={plot.left - 9} y={yp(n)} dy="0.33em" textAnchor="end">
              {formatCount(n)}
            </text>
          </g>
        ))}
        {buckets.map((b, i) => (
          <rect
            key={b.start}
            className="traffic-bars"
            x={xp(i) - width / 2}
            y={b.requests ? yp(b.requests) : base - 1}
            width={width}
            height={b.requests ? base - yp(b.requests) : 1}
            rx={Math.min(2, width / 3)}
          >
            <title>
              {[
                fullDate.format(Date.parse(b.start)),
                formatCount(b.requests) + " requests",
                formatCount(b.clientErrors + b.serverErrors) + " errors",
                formatBytes(b.bytes),
              ].join(" · ")}
            </title>
          </rect>
        ))}
        <polyline className="traffic-errors" points={line} />
        {ticks.map((i) => (
          <text
            className="traffic-tick"
            key={i}
            x={xp(i)}
            y={viewHeight - 12}
            textAnchor={
              i === 0 ? "start" : i === buckets.length - 1 ? "end" : "middle"
            }
          >
            {buckets[i] ? formatAxis.format(Date.parse(buckets[i].start)) : ""}
          </text>
        ))}
      </svg>
      <figcaption className="line traffic-legend small subtle">
        <span>
          <i className="traffic-key-requests" aria-hidden="true" /> Requests
        </span>
        <span>
          <i className="traffic-key-errors" aria-hidden="true" /> HTTP errors
          (4xx + 5xx)
        </span>
      </figcaption>
      <Accordion className="traffic-intervals">
        <Accordion.Item value="intervals">
          <Accordion.Trigger>Interval data</Accordion.Trigger>
          <Accordion.Panel>
            <div
              className={["traffic-interval-scroll", ...focusRing].join(" ")}
              role="region"
              aria-label="Traffic interval table"
              tabIndex={0}
            >
              <table>
                <caption>Intervals for {label}</caption>
                <thead>
                  <tr>
                    <th scope="col">Interval</th>
                    <th scope="col">Requests</th>
                    <th scope="col">HTTP 4xx</th>
                    <th scope="col">HTTP 5xx</th>
                    <th scope="col">Response bytes</th>
                  </tr>
                </thead>
                <tbody>
                  {buckets.map((b) => (
                    <tr key={b.start}>
                      <th scope="row">
                        {fullDate.format(Date.parse(b.start))}
                      </th>
                      <td>{formatCount(b.requests)}</td>
                      <td>{formatCount(b.clientErrors)}</td>
                      <td>{formatCount(b.serverErrors)}</td>
                      <td>{formatCount(b.bytes)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </Accordion.Panel>
        </Accordion.Item>
      </Accordion>
    </figure>
  );
}
