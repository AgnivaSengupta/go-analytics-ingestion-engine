import { scaleLinear } from "d3-scale";
import { ComposableMap, Geographies, Geography } from "react-simple-maps";

const geoUrl = "https://cdn.jsdelivr.net/npm/world-atlas@2/countries-110m.json";

type TopCountry = {
  country: string;
  pageviews: number;
  visitors: number;
  sessions: number;
};

type TopCountriesProps = {
  countries: TopCountry[];
};

const countryAliases: Record<string, string> = {
  "United States of America": "United States",
  "Russian Federation": "Russia",
  "South Korea": "Korea, Republic of",
  "North Korea": "Korea, Democratic People's Republic of",
};

function normalizeCountryName(value: string) {
  return value.trim().toLowerCase();
}

function geographyCountryName(geo: { properties?: { name?: string } }) {
  const name = geo.properties?.name ?? "";
  return countryAliases[name] ?? name;
}

export default function TopCountries({ countries }: TopCountriesProps) {
  const maxVisitors = Math.max(...countries.map((country) => country.visitors), 0);
  const colorScale = scaleLinear<string>()
    .domain([0, Math.max(maxVisitors, 1)])
    .range(["#dbeafe", "#2563eb"]);
  const countryByName = new Map(
    countries.map((country) => [
      normalizeCountryName(country.country),
      country,
    ]),
  );

  return (
    <div className="grid grid-cols-1 lg:grid-cols-[minmax(0,1fr)_400px] gap-8 h-full">
      <div className="w-full h-full min-w-0 min-h-0 flex items-center justify-center">      
        <ComposableMap projectionConfig={{ scale: 150 }} className="w-full h-full max-h-full rsm-svg" >
          <Geographies geography={geoUrl}>
            {({ geographies }) =>
              geographies.map((geo) => {
                const country = countryByName.get(
                  normalizeCountryName(geographyCountryName(geo)),
                );
  
                return (
                  <Geography
                    key={geo.rsmKey}
                    geography={geo}
                    fill={country ? colorScale(country.visitors) : "#c6c6c6"}
                    style={{
                      default: {
                        outline: "none",
                        stroke: "#141414",
                        strokeWidth: 0.4,
                      },
                      hover: {
                        fill: country ? "#1d4ed8" : "#eef2ff",
                        outline: "none",
                        transition: "all 250ms",
                      },
                      pressed: {
                        outline: "none",
                      },
                    }}
                  />
                );
              })
            }
          </Geographies>
        </ComposableMap>
      </div>

      <div className="bg-card rounded-md p-2 max-h-[520px] overflow-y-auto border border-border">
        {countries.length === 0 ? (
          <p className="p-3 text-sm text-zinc-500">No country data for this range.</p>
        ) : (
            <>
              <div className="sticky top-0 z-10 flex items-center justify-between gap-3 rounded-md bg-card px-3 py-2 font-serif text-lg tracking-wider uppercase">
                <h2 className="underline">Countries</h2>
                <h2 className="underline">Visitors</h2>
              </div>
              {countries.map((country) => (
                <div
                  key={country.country}
                  className="flex items-center justify-between gap-3 rounded-md px-4 py-2"
                >
                  <span className="truncate text-sm font-medium text-zinc-800">
                    {country.country}
                  </span>
                  <span className="shrink-0 text-sm font-semibold text-zinc-900">
                    {country.visitors.toLocaleString()}
                  </span>
                </div>
              ))}
            </>
        )}
      </div>
    </div>
  );
}
