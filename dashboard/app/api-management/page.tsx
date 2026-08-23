"use client";

import DashboardLayout from "@/components/DashboardLayout";
import { ProtectedRoute } from "@/components/ProtectedRoute";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { fetchWithAuth } from "@/lib/api";
import {
  Ban,
  ChevronDown,
  ChevronRight,
  Copy,
  KeyRound,
  Plus,
} from "lucide-react";
import { useRouter } from "next/navigation";
import { Fragment, useCallback, useEffect, useMemo, useState } from "react";

type Site = {
  id: string;
  name: string;
  url: string;
  created_at: string;
};

type ApiKey = {
  id: string;
  name: string;
  site_id: string;
  key_type: string;
  created_at: string;
};

type ListSitesResponse = {
  sites: Site[];
};

type ApiKeysResponse = {
  api_keys: ApiKey[];
};

type NewKeyResponse = {
  id: string;
  name: string;
  api_key: string;
  message?: string;
};

function formatDate(value: string) {
  return new Intl.DateTimeFormat("en", {
    month: "short",
    day: "numeric",
    year: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(new Date(value));
}

function getErrorMessage(payload: unknown, fallback: string) {
  if (
    payload &&
    typeof payload === "object" &&
    "error" in payload &&
    typeof payload.error === "string"
  ) {
    return payload.error;
  }

  return fallback;
}

export default function ApiManagementPage() {
  const router = useRouter();
  const [sites, setSites] = useState<Site[]>([]);
  const [apiKeys, setApiKeys] = useState<ApiKey[]>([]);
  const [expandedSites, setExpandedSites] = useState<Set<string>>(new Set());
  const [newKeyNames, setNewKeyNames] = useState<Record<string, string>>({});
  const [revealedKeys, setRevealedKeys] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(true);
  const [workingSiteId, setWorkingSiteId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const keysBySite = useMemo(() => {
    return apiKeys.reduce<Record<string, ApiKey[]>>((acc, key) => {
      acc[key.site_id] = acc[key.site_id] ?? [];
      acc[key.site_id].push(key);
      return acc;
    }, {});
  }, [apiKeys]);

  const loadData = useCallback(async () => {
    try {
      setLoading(true);
      setError(null);

      const [sitesRes, keysRes] = await Promise.all([
        fetchWithAuth("/v1/sites"),
        fetchWithAuth("/v1/api-keys"),
      ]);

      if (sitesRes.status === 401 || keysRes.status === 401) {
        router.replace("/");
        return;
      }

      if (!sitesRes.ok || !keysRes.ok) {
        throw new Error("Failed to load API management data");
      }

      const sitesData = (await sitesRes.json()) as ListSitesResponse;
      const keysData = (await keysRes.json()) as ApiKeysResponse;
      setSites(sitesData.sites ?? []);
      setApiKeys(keysData.api_keys ?? []);
    } catch (err) {
      setError(
        err instanceof Error ? err.message : "Failed to load API management data",
      );
    } finally {
      setLoading(false);
    }
  }, [router]);

  useEffect(() => {
    loadData();
  }, [loadData]);

  function toggleSite(siteId: string) {
    setExpandedSites((current) => {
      const next = new Set(current);
      if (next.has(siteId)) {
        next.delete(siteId);
      } else {
        next.add(siteId);
      }
      return next;
    });
  }

  async function handleCreateKey(siteId: string) {
    const name = newKeyNames[siteId]?.trim();
    if (!name) {
      setError("Enter a key name before creating an API key");
      return;
    }

    try {
      setWorkingSiteId(siteId);
      setError(null);

      const response = await fetchWithAuth("/v1/create-api-key", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ site_id: siteId, name }),
      });

      if (!response.ok) {
        const payload = await response.json().catch(() => null);
        throw new Error(getErrorMessage(payload, "Failed to create API key"));
      }

      const data = (await response.json()) as NewKeyResponse;
      setRevealedKeys((current) => ({ ...current, [siteId]: data.api_key }));
      setNewKeyNames((current) => ({ ...current, [siteId]: "" }));
      await loadData();
      setExpandedSites((current) => new Set(current).add(siteId));
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to create API key");
    } finally {
      setWorkingSiteId(null);
    }
  }

  async function handleRevokeKey(keyId: string) {
    try {
      setError(null);

      const response = await fetchWithAuth("/v1/revoke-api-key", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ key_id: keyId }),
      });

      if (!response.ok) {
        const payload = await response.json().catch(() => null);
        throw new Error(getErrorMessage(payload, "Failed to revoke API key"));
      }

      setApiKeys((current) => current.filter((key) => key.id !== keyId));
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to revoke API key");
    }
  }

  async function copyKey(siteId: string) {
    const key = revealedKeys[siteId];
    if (!key) {
      return;
    }
    await navigator.clipboard.writeText(key);
  }

  return (
    <ProtectedRoute>
      <DashboardLayout>
        <main className="max-w-6xl h-full flex flex-col px-8 w-full">
          <div className="flex items-center justify-between gap-4">
            <div>
              <h1 className="font-serif text-4xl tracking-wide">
                API Management
              </h1>
              <p className="mt-2 text-sm text-zinc-500">
                Manage active ingestion keys for each site.
              </p>
            </div>

            <Button
              variant="outline"
              size="lg"
              className="cursor-pointer"
              onClick={loadData}
              disabled={loading}
            >
              Refresh
            </Button>
          </div>

          <div className="my-10 flex-1 min-h-0 overflow-y-auto rounded-md border border-gray-200 bg-[#F8FAFB] p-3 shadow-sm">
            {loading ? (
              <div className="p-6 text-sm text-zinc-600">Loading API keys...</div>
            ) : null}

            {!loading && error ? (
              <div className="mb-3 rounded-md border border-red-100 bg-red-50 p-3 text-sm text-red-700">
                {error}
              </div>
            ) : null}

            {!loading && sites.length === 0 ? (
              <div className="rounded-md bg-card p-6 text-sm text-zinc-500">
                No sites found. Create a site before adding API keys.
              </div>
            ) : null}

            {!loading && sites.length > 0 ? (
              <div className="overflow-hidden rounded-md bg-card">
                <table className="w-full border-collapse text-left text-sm">
                  <thead className="border-b border-gray-100 bg-zinc-50 text-xs uppercase tracking-wide text-zinc-500">
                    <tr>
                      <th className="w-10 px-3 py-3"></th>
                      <th className="px-3 py-3 font-medium">Site</th>
                      <th className="px-3 py-3 font-medium">Domain</th>
                      <th className="px-3 py-3 font-medium">Active keys</th>
                      <th className="px-3 py-3 font-medium">Newest key</th>
                    </tr>
                  </thead>
                  <tbody>
                    {sites.map((site) => {
                      const siteKeys = keysBySite[site.id] ?? [];
                      const isExpanded = expandedSites.has(site.id);
                      const newestKey = siteKeys[0];

                      return (
                        <Fragment key={site.id}>
                          <tr
                            className="border-b border-gray-100 hover:bg-zinc-50"
                          >
                            <td className="px-3 py-3">
                              <Button
                                variant="ghost"
                                size="icon-sm"
                                className="cursor-pointer"
                                onClick={() => toggleSite(site.id)}
                                aria-label={isExpanded ? "Collapse" : "Expand"}
                              >
                                {isExpanded ? <ChevronDown /> : <ChevronRight />}
                              </Button>
                            </td>
                            <td className="px-3 py-3">
                              <div className="flex items-center gap-2">
                                <div className="flex size-8 items-center justify-center rounded-md border border-gray-100 bg-zinc-50">
                                  <KeyRound className="size-4 text-zinc-600" />
                                </div>
                                <span className="font-medium text-zinc-900">
                                  {site.name}
                                </span>
                              </div>
                            </td>
                            <td className="px-3 py-3 font-mono text-xs text-zinc-500">
                              {site.url}
                            </td>
                            <td className="px-3 py-3 text-zinc-800">
                              {siteKeys.length}
                            </td>
                            <td className="px-3 py-3 text-zinc-500">
                              {newestKey ? formatDate(newestKey.created_at) : "-"}
                            </td>
                          </tr>

                          {isExpanded ? (
                            <tr className="border-b border-gray-100 bg-zinc-50/70">
                              <td></td>
                              <td colSpan={4} className="px-3 py-4">
                                <div className="rounded-md border border-gray-200 bg-white p-3">
                                  <div className="mb-3 flex flex-col gap-3 sm:flex-row sm:items-end">
                                    <div className="flex-1">
                                      <div className="mb-1 text-xs font-medium text-zinc-500">
                                        New key name
                                      </div>
                                      <Input
                                        value={newKeyNames[site.id] ?? ""}
                                        onChange={(event) =>
                                          setNewKeyNames((current) => ({
                                            ...current,
                                            [site.id]: event.target.value,
                                          }))
                                        }
                                        placeholder="Production ingest key"
                                      />
                                    </div>
                                    <Button
                                      size="lg"
                                      className="cursor-pointer"
                                      onClick={() => handleCreateKey(site.id)}
                                      disabled={workingSiteId === site.id}
                                    >
                                      <Plus />
                                      Create key
                                    </Button>
                                  </div>

                                  {revealedKeys[site.id] ? (
                                    <div className="mb-3 flex items-center gap-2 rounded-md border border-amber-200 bg-amber-50 p-2">
                                      <code className="min-w-0 flex-1 truncate text-xs text-amber-900">
                                        {revealedKeys[site.id]}
                                      </code>
                                      <Button
                                        variant="outline"
                                        size="icon"
                                        className="cursor-pointer bg-white"
                                        onClick={() => copyKey(site.id)}
                                        aria-label="Copy new API key"
                                      >
                                        <Copy />
                                      </Button>
                                    </div>
                                  ) : null}

                                  <table className="w-full border-collapse text-left text-sm">
                                    <thead className="border-b border-gray-100 text-xs uppercase tracking-wide text-zinc-500">
                                      <tr>
                                        <th className="px-3 py-2 font-medium">
                                          Key name
                                        </th>
                                        <th className="px-3 py-2 font-medium">
                                          Type
                                        </th>
                                        <th className="px-3 py-2 font-medium">
                                          Created
                                        </th>
                                        <th className="px-3 py-2 text-right font-medium">
                                          Action
                                        </th>
                                      </tr>
                                    </thead>
                                    <tbody>
                                      {siteKeys.length === 0 ? (
                                        <tr>
                                          <td
                                            colSpan={4}
                                            className="px-3 py-5 text-center text-sm text-zinc-500"
                                          >
                                            No active API keys for this site.
                                          </td>
                                        </tr>
                                      ) : (
                                        siteKeys.map((key) => (
                                          <tr
                                            key={key.id}
                                            className="border-b border-gray-50 last:border-0"
                                          >
                                            <td className="px-3 py-2 font-medium text-zinc-900">
                                              {key.name}
                                            </td>
                                            <td className="px-3 py-2 text-zinc-500">
                                              {key.key_type}
                                            </td>
                                            <td className="px-3 py-2 text-zinc-500">
                                              {formatDate(key.created_at)}
                                            </td>
                                            <td className="px-3 py-2 text-right">
                                              <Button
                                                variant="destructive"
                                                size="sm"
                                                className="cursor-pointer"
                                                onClick={() =>
                                                  handleRevokeKey(key.id)
                                                }
                                              >
                                                <Ban />
                                                Revoke
                                              </Button>
                                            </td>
                                          </tr>
                                        ))
                                      )}
                                    </tbody>
                                  </table>
                                </div>
                              </td>
                            </tr>
                          ) : null}
                        </Fragment>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            ) : null}
          </div>
        </main>
      </DashboardLayout>
    </ProtectedRoute>
  );
}
