type Call = (method: string, path: string, data?: unknown) => Promise<unknown>;

// Own the resource as soon as the server returns its ID, not after the target
// succeeds. The caller takes over cleanup only on a successful return.
export async function createPangolinResource(
  call: Call,
  org: string,
  siteId: number,
  name: string,
): Promise<number> {
  const created = (await call("PUT", `/org/${org}/resource`, {
    name,
    subdomain: name,
    domainId: "domain1",
    mode: "http",
  })) as { resourceId?: unknown } | null | undefined;
  const id = created?.resourceId;
  if (typeof id !== "number" || !Number.isSafeInteger(id) || id <= 0)
    throw new Error("Pangolin did not return a valid resource ID.");

  try {
    await call("PUT", `/resource/${id}/target`, {
      siteId,
      ip: "10.20.30.40",
      port: 8080,
      method: "http",
      enabled: true,
    });
    return id;
  } catch (error) {
    try {
      await call("DELETE", `/resource/${id}`);
    } catch (cleanupError) {
      throw new AggregateError(
        [error, cleanupError],
        `Pangolin target setup and cleanup failed for resource ${id}.`,
      );
    }
    throw error;
  }
}
