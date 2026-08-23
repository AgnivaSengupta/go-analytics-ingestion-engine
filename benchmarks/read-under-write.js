import grpc from "k6/net/grpc";
import { check, sleep } from "k6";

const client = new grpc.Client();
client.load(["pb"], "analytics.proto");

export const options = {
  scenarios: {
    readers: {
      executor: "constant-vus",
      vus: Number(__ENV.GRPC_VUS || 5),
      duration: __ENV.GRPC_DURATION || "2m",
    },
  },
};

export default function () {
  client.connect(__ENV.GRPC_ADDR || "localhost:50051", { plaintext: true });
  const response = client.invoke("analytics.AnalyticsService/GetPostStats", {
    post_id: __ENV.POST_ID || "post-1",
    time_range: __ENV.TIME_RANGE || "24h",
  });

  check(response, {
    "grpc status ok": (r) => r && r.status === 0,
  });

  client.close();
  sleep(1);
}
