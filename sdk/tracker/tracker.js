(function (global) {
  const SESSION_IDLE_MS = 30 * 60 * 1000;

  // crypto.randomUUID only exists on HTTPS and localhost; getRandomValues
  // works everywhere, including plain-http sites.
  function newId() {
    const b = crypto.getRandomValues(new Uint8Array(16));
    return "id_" + Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
  }

  // localStorage throws when storage is blocked; fall back to memory so
  // tracking still works for the current page.
  function safeStorage() {
    const mem = {};
    return {
      get(k) {
        try {
          return localStorage.getItem(k);
        } catch (e) {
          return mem[k] || null;
        }
      },
      set(k, v) {
        try {
          localStorage.setItem(k, v);
        } catch (e) {
          mem[k] = v;
        }
      },
    };
  }

  class AnalyticsEngine {
    constructor(config) {
      this.siteId = config.siteId;
      this.apiKey = config.apiKey;
      this.endpoint = config.endpoint || "http://localhost:8080/v1/ingest";

      this.queue = [];
      this.flushInterval = config.flushInterval || 5000;
      this.maxQueueLength = config.maxQueueLength || 10;

      this.store = safeStorage();
      this.visitorId = this.store.get("ae_visitor_id") || newId();
      this.store.set("ae_visitor_id", this.visitorId);

      this._startBatcher();
      this._registerUnloadHandler();
    }

    // One session per visitor across all tabs; a new one starts after 30
    // minutes without events, like most analytics tools.
    _session() {
      const now = Date.now();
      let s = null;
      try {
        s = JSON.parse(this.store.get("ae_session") || "null");
      } catch (e) {}
      if (!s || now - s.last > SESSION_IDLE_MS) s = { id: newId() };
      s.last = now;
      this.store.set("ae_session", JSON.stringify(s));
      return s.id;
    }

    track(eventName, eventType, properties = {}) {
      const event = {
        event_id: "evt_" + newId().slice(3),
        site_id: this.siteId,
        visitor_id: this.visitorId,
        session_id: this._session(),
        event_name: eventName,
        event_type: eventType,
        occurred_at: new Date().toISOString(),
        page_url: window.location.href,
        page_path: window.location.pathname,
        referrer: document.referrer || "",
        properties: properties,
      };

      this.queue.push(event);

      if (this.queue.length >= this.maxQueueLength) {
        this._flush();
      }
    }

    trackPageView(properties = {}) {
      this.track("page_view", "page", { title: document.title, ...properties });
    }

    _startBatcher() {
      setInterval(() => {
        if (this.queue.length > 0) {
          this._flush();
        }
      }, this.flushInterval);
    }

    _registerUnloadHandler() {
      document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "hidden" && this.queue.length > 0) {
          this._flush(true);
        }
      });
    }

    async _flush(isUnloading = false) {
      if (this.queue.length === 0) return;

      const batch = [...this.queue];
      this.queue = [];

      try {
        const response = await fetch(this.endpoint, {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            Authorization: `Bearer ${this.apiKey}`,
          },
          body: JSON.stringify({ events: batch }),
          keepalive: isUnloading,
        });

        if (response.status === 429 || response.status >= 500) {
          console.warn(
            "Analytics Engine: Transient error, requeuing batch. Status:",
            response.status,
          );
          this.queue = batch.concat(this.queue);
        }
        const MAX_FALLBACK_QUEUE_SIZE = 100;
        if (this.queue.length > MAX_FALLBACK_QUEUE_SIZE) {
          // Keep only the newest 100 events
          this.queue = this.queue.slice(-MAX_FALLBACK_QUEUE_SIZE);
        }
      } catch (error) {
        console.error("[Analytics Engine] Failed to flush events", error);
        this.queue = batch.concat(this.queue);
        const MAX_FALLBACK_QUEUE_SIZE = 100;
        if (this.queue.length > MAX_FALLBACK_QUEUE_SIZE) {
          // Keep only the newest 100 events
          this.queue = this.queue.slice(-MAX_FALLBACK_QUEUE_SIZE);
        }
      }
    }
  }

  global.AnalyticsEngine = AnalyticsEngine;
})(window);
