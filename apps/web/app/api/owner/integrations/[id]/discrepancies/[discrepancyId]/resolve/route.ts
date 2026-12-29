import { seatdProxy } from "../../../../../../../../lib/seatd-api";

export async function POST(
  request: Request,
  context: { params: Promise<{ id: string; discrepancyId: string }> },
) {
  const { id, discrepancyId } = await context.params;
  return seatdProxy(
    `/v1/integrations/${id}/discrepancies/${discrepancyId}/resolve`,
    request,
  );
}
