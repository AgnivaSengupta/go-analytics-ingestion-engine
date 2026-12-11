// import { TopSourcesType } from "@/app/sites/[site_id]/page";
import React from "react";

const channels = [
  {
    name: "Instagram",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#e1306c"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <rect x="2" y="2" width="20" height="20" rx="5" ry="5"></rect>
        <path d="M16 11.37A4 4 0 1 1 12.63 8 4 4 0 0 1 16 11.37z"></path>
        <line x1="17.5" y1="6.5" x2="17.51" y2="6.5"></line>
      </svg>
    ),
    bgColor: "bg-pink-50",
  },
  {
    name: "Facebook",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#1877F2"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="M18 2h-3a5 5 0 0 0-5 5v3H7v4h3v8h4v-8h3l1-4h-4V7a1 1 0 0 1 1-1h3z"></path>
      </svg>
    ),
    bgColor: "bg-blue-50",
  },
  {
    name: "Google",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#4285F4" // Google Blue
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="M12 5.38c1.62 0 3.06.56 4.21 1.64l3.15-3.15C17.45 2.09 14.97 1 12 1 7.7 1 3.99 3.47 2.18 7.07l3.66 2.84c.87-2.6 3.3-4.53 6.16-4.53z" />
        <path d="M23.49 12.27c0-.79-.07-1.54-.19-2.27H12v4.51h6.47c-.29 1.48-1.14 2.73-2.4 3.58l3.71 2.88c2.16-1.99 3.42-4.93 3.42-8.7z" />
        <path d="M5.84 14.09c-.22-.66-.35-1.36-.35-2.09s.13-1.43.35-2.09V7.07H2.18C1.43 8.55 1 10.22 1 12s.43 3.45 1.18 4.93l3.66-2.84z" />
        <path d="M12 23c2.97 0 5.46-1 7.28-2.69l-3.71-2.88c-1.01.67-2.31 1.07-3.57 1.07-2.86 0-5.29-1.93-6.16-4.53l-3.66 2.84C3.99 20.53 7.7 23 12 23z" />
      </svg>
    ),
    bgColor: "bg-red-50",
  },
  {
    name: "Twitter",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#000000"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="M4 4l11.733 16h4.267l-11.733-16z"></path>
        <path d="M4 20l6.768-6.768m2.46-2.46L20 4"></path>
      </svg>
    ),
    bgColor: "bg-gray-100",
  },

  {
    name: "LinkedIn",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#0077B5"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="M16 8a6 6 0 0 1 6 6v7h-4v-7a2 2 0 0 0-2-2 2 2 0 0 0-2 2v7h-4v-7a6 6 0 0 1 6-6z"></path>
        <rect x="2" y="9" width="4" height="12"></rect>
        <circle cx="4" cy="4" r="2"></circle>
      </svg>
    ),
    bgColor: "bg-blue-50",
  },
  {
    name: "WhatsApp",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#25D366"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="M21 11.5a8.38 8.38 0 0 1-.9 3.8 8.5 8.5 0 1 1-7.6-10.6 8.38 8.38 0 0 1 3.8.9L21 3z"></path>
      </svg>
    ),
    bgColor: "bg-green-50",
  },
  {
    name: "YouTube",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#FF0000"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="M22.54 6.42a2.78 2.78 0 0 0-1.94-2C18.88 4 12 4 12 4s-6.88 0-8.6.46a2.78 2.78 0 0 0-1.94 2A29 29 0 0 0 1 11.75a29 29 0 0 0 .46 5.33A2.78 2.78 0 0 0 3.4 19c1.72.46 8.6.46 8.6.46s6.88 0 8.6-.46a2.78 2.78 0 0 0 1.94-2 29 29 0 0 0 .46-5.25 29 29 0 0 0-.46-5.33z"></path>
        <polygon points="9.75 15.02 15.5 11.75 9.75 8.48 9.75 15.02"></polygon>
      </svg>
    ),
    bgColor: "bg-red-50",
  },
  {
    name: "Email",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#64748b"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <rect x="2" y="4" width="20" height="16" rx="2"></rect>
        <path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"></path>
      </svg>
    ),
    bgColor: "bg-slate-50",
  },
  {
    name: "TikTok",
    icon: (
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="#000000"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="M9 12a4 4 0 1 0 4 4V4a5 5 0 0 0 5 5"></path>
      </svg>
    ),
    bgColor: "bg-gray-100",
  },
];

type TopSourcesType = {
  source: string;
  medium: string;
  campaign: string;
  referrer: string;
  visitors: number;
  sessions: number;
};

type TopChannelsProps = {
  sources: TopSourcesType[];
};

export function TopChannels({ sources }: TopChannelsProps) {
  // 32 bars to represent the distribution visually
  const totalBars = 32;
  const organicBars = Math.floor(totalBars * 0.58);

  const getChannelData = (srcName: string) => {
    const match = channels.find(
      (c) => c.name.toLowerCase() === srcName.toLowerCase(),
    );

    return (
      match || {
        name: srcName,
        icon: (
          <svg
            width="18"
            height="18"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
          >
            <circle cx="12" cy="12" r="10" />
            <line x1="12" y1="16" x2="12" y2="12" />
            <line x1="12" y1="8" x2="12.01" y2="8" />
          </svg>
        ),
        bgColor: "bg-gray-50",
      }
    );
  };

  return (
    <div className="flex flex-col h-full bg-[#F8FAFB] rounded-md border border-gray-200 shadow-sm p-4">
      <h3 className="text-2xl font-serif text-gray-900 mb-2 px-1">Channels</h3>

      {/* Channels List */}
      <div className="bg-card rounded-md p-1 max-h-[420px] overflow-y-auto">
        <div className="flex flex-col gap-1">
          {sources.length === 0 ? (
            <p className="p-4 text-sm text-zinc-500">No channel data for this range.</p>
          ) : null}
          {sources.map((source) => {
            const channelInfo = getChannelData(source.source);

            return (
              <div
                key={source.source}
                className="flex items-center gap-3 p-2 rounded-md hover:bg-gray-100 transition-colors cursor-pointer"
              >
                <div className="flex gap-3 items-center">
                  <div
                    className={`w-9 h-9 rounded-lg flex items-center justify-center border border-gray-100 shadow-sm ${channelInfo.bgColor}`}
                  >
                    {channelInfo.icon}
                  </div>
                  <div className="flex flex-col">
                    <span className="font-medium text-gray-800 text-[15px]">
                      {channelInfo.name}
                    </span>
                    <span className="text-xs text-gray-500">
                      {source.visitors.toLocaleString()} visitors
                    </span>
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
