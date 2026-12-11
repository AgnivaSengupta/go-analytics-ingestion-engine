"use client";

import DashboardLayout from "@/components/DashboardLayout";
import { ProtectedRoute } from "@/components/ProtectedRoute";
import AddSiteDialog from "@/components/SiteAddDialog";
import { Site, SiteCard, SiteCardSkeleton } from "@/components/SiteCard";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { fetchWithAuth } from "@/lib/api";
import { Globe, KeyRound, Plus } from "lucide-react";
import Link from "next/link";
import { useEffect, useState } from "react";

async function errorMessage(res: Response, fallback: string) {
  const body = (await res.json().catch(() => null)) as { error?: string } | null;
  return body?.error ?? fallback;
}

export default function Sites() {
  const [addOpen, setAddOpen] = useState(false);
  const [sites, setSites] = useState<Site[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [pendingDelete, setPendingDelete] = useState<Site | null>(null);
  const [deleting, setDeleting] = useState(false);

  useEffect(() => {
    fetchWithAuth("/v1/sites")
      .then(async (res) => {
        if (!res.ok) throw new Error(await errorMessage(res, "Failed to load sites"));
        const data = (await res.json()) as { sites?: Site[] };
        setSites(data.sites ?? []);
      })
      .catch((err) => setError(err instanceof Error ? err.message : "Failed to load sites"))
      .finally(() => setLoading(false));
  }, []);

  const handleSiteCreated = (site: Site) => {
    setSites((current) => [site, ...current]);
    setError(null);
    // Keep the dialog open: it switches to the install guide.
  };

  const confirmDelete = async () => {
    if (!pendingDelete) return;
    setDeleting(true);
    try {
      const res = await fetchWithAuth(`/v1/sites/${pendingDelete.id}`, { method: "DELETE" });
      if (!res.ok) throw new Error(await errorMessage(res, "Failed to delete site"));
      setSites((current) => current.filter((s) => s.id !== pendingDelete.id));
      setPendingDelete(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to delete site");
      setPendingDelete(null);
    } finally {
      setDeleting(false);
    }
  };

  return (
    <ProtectedRoute>
      <DashboardLayout>
        <main className="w-full max-w-6xl overflow-y-auto px-8 pb-12">
          <div className="flex flex-wrap items-end justify-between gap-4 border-b border-gray-100 pb-6">
            <div>
              <h1 className="font-serif text-4xl tracking-wide text-gray-900">Sites</h1>
              <p className="mt-1 text-sm text-gray-500">
                {loading
                  ? "Loading…"
                  : `${sites.length} ${sites.length === 1 ? "site" : "sites"} · visitors over the last 30 days`}
              </p>
            </div>
            <div className="flex items-center gap-3">
              <Button variant="outline" size="lg" className="cursor-pointer px-4 text-sm" asChild>
                <Link href="/api-management">
                  <KeyRound />
                  API keys
                </Link>
              </Button>
              <Button size="lg" className="cursor-pointer px-4 text-sm" onClick={() => setAddOpen(true)}>
                <Plus />
                Add site
              </Button>
            </div>
          </div>

          {error ? (
            <div role="alert" className="mt-6 rounded-md border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700">
              {error}
            </div>
          ) : null}

          {loading ? (
            <div className="mt-8 grid gap-5 sm:grid-cols-2 lg:grid-cols-3">
              {[0, 1, 2].map((i) => (
                <SiteCardSkeleton key={i} />
              ))}
            </div>
          ) : sites.length === 0 && !error ? (
            <div className="mt-8 flex flex-col items-center rounded-lg border border-dashed border-gray-300 px-6 py-16 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full bg-gray-100">
                <Globe className="h-6 w-6 text-gray-500" />
              </div>
              <h2 className="mt-4 font-serif text-2xl text-gray-900">No sites yet</h2>
              <p className="mt-1 max-w-sm text-sm text-gray-500">
                Add a site to get an ingest key and a tracking snippet. Visits show up within seconds.
              </p>
              <Button size="lg" className="mt-6 cursor-pointer px-4 text-sm" onClick={() => setAddOpen(true)}>
                <Plus />
                Add your first site
              </Button>
            </div>
          ) : (
            <div className="mt-8 grid gap-5 sm:grid-cols-2 lg:grid-cols-3">
              {sites.map((site) => (
                <SiteCard key={site.id} site={site} onDelete={setPendingDelete} />
              ))}
            </div>
          )}

          <AddSiteDialog open={addOpen} onOpenChange={() => setAddOpen(false)} onSiteCreated={handleSiteCreated} />

          <Dialog open={pendingDelete !== null} onOpenChange={(open) => !open && !deleting && setPendingDelete(null)}>
            <DialogContent className="rounded-md sm:max-w-[420px]">
              <DialogHeader>
                <DialogTitle className="font-serif text-2xl tracking-wide">Delete {pendingDelete?.name}?</DialogTitle>
                <DialogDescription>
                  The site disappears from your dashboard and its ingest keys stop working immediately. Trackers
                  still installed on it will be rejected.
                </DialogDescription>
              </DialogHeader>
              <DialogFooter>
                <Button
                  variant="outline"
                  className="cursor-pointer"
                  disabled={deleting}
                  onClick={() => setPendingDelete(null)}
                >
                  Cancel
                </Button>
                <Button variant="destructive" className="cursor-pointer" disabled={deleting} onClick={confirmDelete}>
                  {deleting ? "Deleting…" : "Delete site"}
                </Button>
              </DialogFooter>
            </DialogContent>
          </Dialog>
        </main>
      </DashboardLayout>
    </ProtectedRoute>
  );
}
