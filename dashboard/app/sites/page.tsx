"use client";

import DashboardLayout from "@/components/DashboardLayout";
import { ProtectedRoute } from "@/components/ProtectedRoute";
import AddSiteDialog from "@/components/SiteAddDialog";
import SiteCard from "@/components/SiteCard";
import { Button } from "@/components/ui/button";
import { fetchWithAuth } from "@/lib/api";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useState } from "react";

type Site = {
  id: string;
  name: string;
  url: string;
  created_at: string;
};

type ListSitesResponse = {
  sites: Site[];
};

export default function Sites() {
  const router = useRouter();
  const [open, setOpen] = useState(false);
  const [sites, setSites] = useState<Site[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    async function loadSites() {
      try {
        setLoading(true);
        setError(null);

        const response = await fetchWithAuth("/v1/sites", {
          method: "GET",
        });

        if (response.status === 401) {
          router.replace("/");
          return;
        }

        if (!response.ok) {
          throw new Error("Failed to load sites");
        }

        const data = (await response.json()) as ListSitesResponse;
        setSites(data.sites ?? []);
      } catch (err) {
        const message =
          err instanceof Error ? err.message : "Failed to load sites";
        setError(message);
      } finally {
        setLoading(false);
      }
    }

    loadSites();
  }, [router]);

  const handleCloseAddSiteDialog = () => {
    setOpen(false);
  };

  const handleSiteCreated = (site: Site) => {
    setSites((current) => [site, ...current]);
    setError(null);
    setOpen(false);
  };

  
  const handleSiteDelete = async (siteId: string) => {
    setLoading(true);
    setError(null);
    try {
      const response = await fetchWithAuth(`/v1/sites/${siteId}`, {
        method: "DELETE",
        headers: { "Content-Type": "application/json" },
      })
      
      if (!response.ok) {
        const payload = (await response.json().catch(() => null)) as
          | { error?: string }
          | { error?: { message?: string } }
          | null;
      
        const message =
          typeof payload?.error === "string"
            ? payload.error
            : payload?.error?.message ?? "Failed to delete site";
        throw new Error(message);
        
      }
      setSites((current) => current.filter((site) => site.id !== siteId));
      
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to delete site");
    } finally {
      setLoading(false);
    }
  }
  
  return (
    <ProtectedRoute>
      <DashboardLayout>
        <main className="max-w-6xl h-full flex flex-col px-8 w-full">
          <div className="flex justify-between items-center">
            <div>
              <h1 className="font-serif text-4xl tracking-wide">Sites</h1>
            </div>

            <div className="flex items-center gap-3">
              <Button
                variant="outline"
                size="lg"
                className="text-sm px-4 py-4 cursor-pointer"
                asChild
              >
                <Link href="/api-management">API Management</Link>
              </Button>

              <Button
                size="lg"
                className="text-lg font-serif tracking-widest px-4 py-4 cursor-pointer"
                onClick={() => setOpen(true)}
              >
                + Add Site
              </Button>
            </div>
          </div>

          <div className="flex flex-wrap gap-6 p-8  bg-zinc-100 rounded-lg justify-center items-center flex-1 overflow-y-auto min-h-0 my-10">
            {loading ? <p className="text-zinc-600">Loading sites...</p> : null}

            {!loading && error ? <p className="text-red-600">{error}</p> : null}

            {!loading && !error && sites.length === 0 ? (
              <p className="text-zinc-600">
                No sites yet. Create your first site.
              </p>
            ) : null}

            {!loading && !error
              ? sites.map((site) => (
                  <div key={site.id} onClick={() => router.push(`/sites/${site.id}`)} className="flex justify-start">
                    <SiteCard
                      key={site.id}
                      siteId={site.id}
                      name={site.name}
                      url={site.url}
                      visitorCount="--"
                      onSiteDelete={handleSiteDelete}
                    />
                  </div>
                ))
              : null}
          </div>

          <AddSiteDialog
            open={open}
            onOpenChange={handleCloseAddSiteDialog}
            onSiteCreated={handleSiteCreated}
          />
        </main>
      </DashboardLayout>
    </ProtectedRoute>
  );
}
