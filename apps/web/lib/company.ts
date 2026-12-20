import { discordUrl } from "@/lib/site";

export const company = {
  tradingName: "ellipse Software",
  legalName: "ELLIPSE SOFTWARE LIMITED",
  companyNumber: "16757915",
  jurisdiction: "England and Wales",
  registeredAddress:
    "4th Floor Silverstream House, 45 Fitzroy Street, London, W1T 6EB, United Kingdom",
  address: {
    streetAddress: "4th Floor Silverstream House, 45 Fitzroy Street",
    addressLocality: "London",
    postalCode: "W1T 6EB",
    addressCountry: "GB",
    addressCountryName: "United Kingdom",
  },
  website: "https://ellipse.software",
  privacyEmail: "privacy@ellipse.software",
  legalEmail: "legal@ellipse.software",
  githubOrg: "https://github.com/ellipse-software",
  sameAs: [
    "https://ellipse.software",
    "https://github.com/ellipse-software",
    "https://github.com/ellipse-software/bast",
    discordUrl,
  ],
} as const;

export const legalUpdated = "20 December 2026";
export const legalVersion = "2026-08-22";

export const aboutPath = "/about";
export const contactPath = "/contact";
export const privacyPath = "/privacy";
export const termsPath = "/legal/terms";
export const legalPrivacyPath = "/legal/privacy";
export const cliPath = "/cli";
export const developersPath = "/developers";

export const trademarkNotice =
  "Amazon Web Services, AWS, Google, Google Cloud, Microsoft, Azure, Hetzner, Upstash, Vercel, BitQate, Railway, Fly.io, DigitalOcean, boxd, Stripe, Cloudflare, GitHub, OpenSSH, Termius, PuTTY, MobaXterm, SecureCRT, PostHog, Sentry, Better Stack, and other product or company names used on this site are trademarks or registered trademarks of their respective owners. We do not own those marks. Their use is for identification only and does not imply any affiliation, sponsorship, or endorsement.";
