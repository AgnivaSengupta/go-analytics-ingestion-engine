"use client"

import { useRouter } from "next/navigation";
import { createContext, ReactNode, useContext, useEffect, useState } from "react";

// Auth is an httpOnly session cookie set by the API. The browser sends it
// automatically because /v1/* is proxied through this origin (next.config.ts).

type UserProfile = {
  name: string | null;
};

type AuthContextValue = {
  loading: boolean;
  authenticated: boolean;
  user: UserProfile;
  login: (email: string, password: string) => Promise<void>;
  register: (name: string, email: string, password: string) => Promise<void>;
  logout: () => Promise<void>;
};

const AuthContext = createContext<AuthContextValue | null>(null);

async function errorMessage(res: Response, fallback: string) {
  const body = (await res.json().catch(() => null)) as { error?: string } | null;
  return body?.error ?? fallback;
}

export function AuthProvider({ children }: { children: ReactNode }) {
  const [user, setUser] = useState<UserProfile>({ name: null });
  const [loading, setLoading] = useState(true);
  const router = useRouter();

  useEffect(() => {
    fetch("/v1/auth/me")
      .then(async (res) => {
        if (res.ok) {
          const data = (await res.json()) as { user_name?: string };
          setUser({ name: data.user_name ?? null });
        }
      })
      .catch((error) => console.error("Failed to load session", error))
      .finally(() => setLoading(false));
  }, []);

  async function authenticate(path: string, body: object, fallback: string) {
    const res = await fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    if (!res.ok) {
      throw new Error(await errorMessage(res, fallback));
    }
    const data = (await res.json()) as { user_name?: string };
    setUser({ name: data.user_name ?? null });
    setLoading(false);
  }

  async function login(email: string, password: string) {
    await authenticate("/v1/auth/login", { email, password }, "Login failed");
  }

  async function register(name: string, email: string, password: string) {
    await authenticate("/v1/auth/register", { name, email, password }, "Registration failed");
  }

  async function logout() {
    await fetch("/v1/auth/logout", { method: "POST" }).catch(() => undefined);
    setUser({ name: null });
    router.push("/");
  }

  return (
    <AuthContext.Provider
      value={{ loading, authenticated: user.name !== null, user, login, register, logout }}
    >
      {children}
    </AuthContext.Provider>
  );
}

export function useAuth() {
  const context = useContext(AuthContext);
  if (!context) {
    throw new Error("useAuth must be used within an AuthProvider");
  }
  return context;
}
