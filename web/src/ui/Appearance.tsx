import { type Appearance, useAppearance } from "../lib/appearance";
import { Icon, type IconName } from "./Icon";
import { Menu } from "./Menu";

const CHOICES: [Appearance, string, IconName][] = [
  ["system", "System", "screen"],
  ["light", "Light", "sun"],
  ["dark", "Dark", "moon"],
];

export function AppearanceMenu({ place }: { place?: "end" | "above" }) {
  const [chosen, choose, dark] = useAppearance();
  return (
    <Menu
      label={`Appearance: ${chosen}`}
      title="Appearance"
      className="square"
      face={<Icon name={dark ? "moon" : "sun"} />}
      items={CHOICES.map(([a, name, icon]) => ({ name, icon, checked: a === chosen, act: () => choose(a) }))}
      {...(place !== undefined && { place })}
    />
  );
}
