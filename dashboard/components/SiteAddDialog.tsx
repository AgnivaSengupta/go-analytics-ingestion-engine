"use client"

import { useState } from "react"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "./ui/dialog";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { analyticsOrigin, fetchWithAuth } from "@/lib/api";
import { InstallGuide } from "./InstallGuide";

type Site = {
  id: string;
  name: string;
  url: string;
  created_at: string;
  api_key?: string;
};

type AddSiteDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSiteCreated?: (site: Site) => void;
};

export default function AddSiteDialog({ open, onOpenChange, onSiteCreated }: AddSiteDialogProps) {
  const [isSubmitted, setSubmitted] = useState(false);
  const [loading, setLoading] = useState(false);
  const [trackingId, setTrackingId] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [error, setError] = useState<string | null>(null);

  const [siteName, setSiteName] = useState("");
  const [siteUrl, setSiteUrl] = useState("");

  const origin = analyticsOrigin();

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setLoading(true);
    setError(null);

    try {
      const response = await fetchWithAuth("/v1/sites", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name: siteName.trim(), url: siteUrl.trim() }),
      });

      if (!response.ok) {
        const payload = (await response.json().catch(() => null)) as
          | { error?: string }
          | { error?: { message?: string } }
          | null;
        const message =
          typeof payload?.error === "string"
            ? payload.error
            : payload?.error?.message ?? "Failed to create site";
        throw new Error(message);
      }

      const site = (await response.json()) as Site;
      setTrackingId(site.id);
      setApiKey(site.api_key || "");
      setSubmitted(true);
      onSiteCreated?.(site);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to create site");
    } finally {
      setLoading(false);
    }
  };

  const handleClose = (isOpen: boolean) => {
    onOpenChange(isOpen);
    if (!isOpen) {
      setTimeout(() => {
        setSubmitted(false);
        setSiteName("");
        setSiteUrl("");
        setTrackingId("");
        setApiKey("");
        setError(null);
      }, 300);
    }
  };

  return (
    <Dialog open={open} onOpenChange={handleClose}>
      <DialogContent
        className={`rounded-md max-h-[90vh] overflow-y-auto ${isSubmitted ? "sm:max-w-[640px]" : "sm:max-w-[450px]"}`}
      >
        {!isSubmitted ? (
          <form onSubmit={handleSubmit}>
            <DialogHeader>
              <DialogTitle className="font-serif text-2xl tracking-wide">Add a New Site</DialogTitle>
              <DialogDescription className="text-sm">
                Enter your website details to generate a tracking snippet.
              </DialogDescription>
            </DialogHeader>

            <div className="grid gap-4 py-6">
              <div className="grid gap-2">
                <Label htmlFor="name" className="text-sm">Site Name</Label>
                <Input
                  id="name"
                  placeholder="e.g. My Awesome Blog"
                  value={siteName}
                  onChange={(e) => setSiteName(e.target.value)}
                  required
                />
              </div>
              <div className="grid gap-2">
                <Label htmlFor="url" className="text-sm">Domain URL</Label>
                <Input
                  id="url"
                  placeholder="e.g. https://myblog.com"
                  value={siteUrl}
                  onChange={(e) => setSiteUrl(e.target.value)}
                  required
                  className="text-sm"
                />
              </div>
              {error ? <p className="text-sm text-red-600">{error}</p> : null}
            </div>

            <DialogFooter>
              <Button size='lg' type="button" variant="outline" className="text-sm px-6 cursor-pointer" onClick={() => handleClose(false)}>
                Cancel
              </Button>
              <Button size='lg' type="submit" className="text-sm px-6 cursor-pointer" disabled={loading || !siteName || !siteUrl}>
                {loading ? "Creating..." : "Create Site"}
              </Button>
            </DialogFooter>
          </form>
        ) : (
          <>
            <DialogHeader>
              <span className="text-xs font-semibold uppercase tracking-wide text-green-600">Site created</span>
              <DialogTitle className="font-serif text-2xl">Install the tracker on {siteName.trim()}</DialogTitle>
              <DialogDescription className="text-sm">
                Pick how your site is built and follow the steps. It takes about a minute.
              </DialogDescription>
            </DialogHeader>

            <div className="py-4">
              <InstallGuide siteId={trackingId} apiKey={apiKey} origin={origin} />
            </div>

            <DialogFooter>
              <Button size="lg" onClick={() => handleClose(false)} className="w-full sm:w-auto cursor-pointer text-sm px-4">
                Done
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}
